// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"time"

	"github.com/petenewcomb/streampool/internal/trace"

	"github.com/petenewcomb/streampool/internal/omnipool"
	"github.com/petenewcomb/streampool/internal/workq"
)

// Skimmer is a terminal sink: values arrive via [Skimmer.Submit] /
// [Skimmer.SubmitErr] and are dispatched to the user-supplied skim
// function by whichever goroutine is pumping the bound Wave from outside
// it — a drain or TrySkim caller, or a Submit caller relieving the scope's (see [Run])
// backpressure. One value at a time per pumping goroutine; serialization
// across goroutines is the caller's. Task dispatch lives separately on
// [Launcher] — a Skimmer never runs tasks of its own.
//
// Thread-safety and copying: a Skimmer value is designed to be
// copied. All copies share the same skim function binding, so they
// can be passed by value to goroutines or stored in structures and
// used concurrently.
type Skimmer[T any] struct {
	wave     Wave
	handler  Handler[T]
	workPool *omnipool.Pool[skimWork[T]]
	// reg is the op's backpressure domain (see [Regulator]); nil for the
	// framework's internal sinks, which are not regulated.
	reg *Regulator
	// pc is where the op was made (see [HandlerError]). It is 0 for the framework's
	// internal sinks, which pass on errors that are wrapped already.
	pc uintptr
}

// NewSkimmer creates a Skimmer for value+err dispatch during a Wave's
// drain. The op is wave-agnostic: each dispatch resolves the target wave
// from the ambient body ctx, or bind one explicitly with [Skimmer.In]
// (required at top level). One Skimmer can thus be reused across waves.
//
// For closure-based handlers, wrap in [HandlerFunc] at the
// call site; struct implementations of Handler[T] support the
// alloc-free hot path.
//
// opts set the op's [Regulator]: by default the one of this call's site;
// see [RegulatedBy] and [RegulatedAtCaller].
func NewSkimmer[T any](
	handler Handler[T],
	opts ...RegulationOption,
) Skimmer[T] {
	reg, pc := resolveSite(opts)
	return newSkimmer(handler, reg, pc)
}

func newSkimmer[T any](handler Handler[T], reg *Regulator, pc uintptr) Skimmer[T] {
	if handler == nil {
		panic("handler must be non-nil")
	}
	return Skimmer[T]{
		handler:  handler,
		workPool: omnipool.For[skimWork[T]](),
		reg:      reg,
		pc:       pc,
	}
}

// In returns a copy of the Skimmer bound to wave, so its dispatches place
// work in wave instead of the ambient (body-ctx) wave. Use at top level (no
// ambient wave) or to redirect work into another wave.
func (s Skimmer[T]) In(wave Wave) Skimmer[T] {
	s.wave = wave
	return s
}

// InDefaultWave is [Skimmer.In] for the default wave of ctx's scope (see [Run]), which is
// where an op without a wave submits to at the scope's top level. It panics if ctx has no
// scope. In a follow-up the scope is the one where that was registered.
func (s Skimmer[T]) InDefaultWave(ctx context.Context) Skimmer[T] {
	return s.In(defaultWaveOf(ctx))
}

// NewFnSkimmer creates a Skimmer from a closure-based handler for
// drain-time dispatch. Convenience wrapper for
// `NewSkimmer(NewHandler(handle))`. T is inferred from handle's value
// parameter. Wave-agnostic; see [NewSkimmer] and [Skimmer.In].
func NewFnSkimmer[T any](
	handle func(ctx context.Context, value T, err error) error,
	opts ...RegulationOption,
) Skimmer[T] {
	reg, pc := resolveSite(opts)
	return newSkimmer(NewHandler(handle), reg, pc)
}

// ErrSkimmer is the [Skimmer][struct{}] case viewed as an err sink
// — a drain-time sink that processes err results via an
// err-receiving handler. Typically constructed via [NewErrSkimmer],
// which pairs with the [ErrHandler] / [ErrHandlerFunc] adapter.
type ErrSkimmer = Skimmer[struct{}]

// NewErrSkimmer creates a Skimmer for an err-receiving handler for
// drain-time dispatch. Convenience wrapper for
// `NewSkimmer(NewErrHandler(handle))`. Wave-agnostic; see [NewSkimmer]
// and [Skimmer.In].
func NewErrSkimmer(handle func(ctx context.Context, err error) error, opts ...RegulationOption) ErrSkimmer {
	reg, pc := resolveSite(opts)
	return newSkimmer(NewErrHandler(handle), reg, pc)
}

// newInternalSkimmer constructs a Skimmer used by the framework for
// error-routing sinks owned by ops (Launcher, Funnel). It has no
// Wave because the framework dispatches through it via the
// lower-level submit() helper with an explicit target Wave rather
// than the public Submit API. Must not be exposed to user code —
// calling the public Submit / SubmitErr methods on it would
// dereference a nil wave.
func newInternalSkimmer[T any](
	handler Handler[T],
) Skimmer[T] {
	return Skimmer[T]{
		handler:  handler,
		workPool: omnipool.For[skimWork[T]](),
	}
}

// PC is as [Launcher.PC].
func (s Skimmer[T]) PC() uintptr { return s.pc }

// Submit posts a value to the Skimmer's queue for later dispatch
// by a pump of the bound Wave's scope. Sugar for
// SubmitResult(ctx, value, nil).
func (s Skimmer[T]) Submit(
	ctx context.Context,
	value T,
) error {
	return s.SubmitResult(ctx, value, nil)
}

// SubmitErr posts an err-only result to the Skimmer's queue. Sugar
// for SubmitResult(ctx, *new(T), err). Meaningful primarily when
// T = struct{} (the err-sink pattern, typically paired with
// [ErrHandler]); for other T, the handler receives the
// type's zero value alongside the err.
func (s Skimmer[T]) SubmitErr(
	ctx context.Context,
	err error,
) error {
	var zero T
	return s.SubmitResult(ctx, zero, err)
}

// SubmitResult posts a (value, err) pair to the Skimmer's queue
// for later dispatch by a pump of the bound Wave's scope. The pair
// is forwarded to the skim handler as-is; sinks that genuinely
// want both halves of a Go result tuple use this form.
func (s Skimmer[T]) SubmitResult(
	ctx context.Context,
	value T,
	err error,
) error {
	traceRegion := "Skimmer.SubmitResult"
	defer trace.StartRegion(ctx, traceRegion).End()

	_, serr := s.TrySubmitResult(ctx, Forever, value, err)
	return serr
}

// TrySubmit is Submit that waits no longer than deadline (see [Forever]).
// Sugar for TrySubmitResult(ctx, deadline, value, nil).
func (s Skimmer[T]) TrySubmit(
	ctx context.Context,
	deadline time.Time,
	value T,
) (bool, error) {
	return s.TrySubmitResult(ctx, deadline, value, nil)
}

// TrySubmitErr is SubmitErr that waits no longer than deadline. Sugar for TrySubmitResult(ctx, deadline, *new(T), err).
func (s Skimmer[T]) TrySubmitErr(
	ctx context.Context,
	deadline time.Time,
	err error,
) (bool, error) {
	var zero T
	return s.TrySubmitResult(ctx, deadline, zero, err)
}

// TrySubmitResult is SubmitResult that waits no longer than deadline. It
// returns (true, nil) if the value was accepted, (false, nil) if it could not
// be before the deadline, and an error for any other failure. See [Forever]
// for the rules.
func (s Skimmer[T]) TrySubmitResult(
	ctx context.Context,
	deadline time.Time,
	value T,
	err error,
) (bool, error) {
	traceRegion := "Skimmer.TrySubmitResult"
	defer trace.StartRegion(ctx, traceRegion).End()

	src, srcErr := pinSource(ctx)
	if srcErr != nil {
		return false, srcErr
	}
	defer unrefMeta(src)
	target, pinned, ok := resolveWave(s.wave, ctx)
	if !ok {
		return false, ErrWaveDone // the bound wave has drained
	}
	defer target.releaseResolved(pinned)
	if err := target.vetScope(); err != nil {
		return false, err
	}
	// Mint-or-reuse a meta: in-body submits reuse the ambient body meta; a top-level
	// op.In(wave).Submit from a bare ctx mints a fresh top-level meta (and a
	// cross-wave submit redirects into target, recording the source as parent). No
	// ctx-type restriction — a value may be submitted to a skimmer from anywhere.
	ctx, meta, owned := target.topLevelCtxMeta(ctx, skimContext, func(contextType) {})
	if owned {
		// The submit uses the minted meta only synchronously (skimWork captures
		// riders by value with its own refs; nothing retains the meta), so the
		// dispatch releases it — recycling rides the unrefMeta cascade.
		defer releaseTopLevelContext(ctx)
	}

	return s.submit(ctx, meta, value, err, deadline)
}

// boundSkimWork interface allows type erasure for skimWork instances
type boundSkimWork interface {
	workq.Work
	// countSkim puts the value in its scope's unskimmed count, once, just
	// before its accept.
	countSkim()
}

type skimWork[T any] struct {
	poolWork
	// counted marks the value as in its scope's unskimmed count.
	counted bool
	// body is the meta whose skims count has the value, or nil for a
	// top-level submit; submitMeta keeps it alive.
	body    *ctxMeta
	wave    *waveImpl
	pool    *omnipool.Pool[skimWork[T]]
	handler Handler[T]
	value   T
	err     error
	// riders is the producing item's flow rider chain, captured at submit and held
	// (node + instance refs) until Free. A skim result is a flow CONTINUATION, not a
	// fan-in (CP-F7): the handler runs under the ITEM's riders (shadowing the
	// driver's — the item descends from it), and holding the refs keeps a tag
	// follow-up from firing while the result awaits skimming. nil for a result
	// submitted from a rider-free ctx.
	riders *flowRiderNode
	// itemMeta is the per-item child meta the handler ran under (Execute),
	// retained past the handler so Free can pass it as the LAST CARRIER of any
	// fire its rider release triggers (driver-contexts.md, "Fire"): the item's
	// refs are what end the flow here, and the item's continuation context is
	// the handler's per-item meta. nil when the work is freed without
	// executing; submitMeta is the carrier then.
	itemMeta *ctxMeta
	// reg is the skimmer's Regulator, for the handler's meta.
	reg *Regulator
	pc  uintptr // of the op, or 0
	// submitMeta is the meta the item was submitted under, pinned from the
	// submit to Free: the item's context before its handler runs, from which
	// it captured its riders. Free passes it as the LAST CARRIER when the
	// item is freed without executing (PN 2026-11-30: work that did not run
	// still has a context, and its fire continues it).
	submitMeta *ctxMeta
}

// captureRiders records the producing item's rider chain and takes the carrier
// refs (node + instance) that hold it alive from submit until Free — overlapping
// the item's own refs, so the chain never transits unreferenced.
func (wk *skimWork[T]) captureRiders(riders *flowRiderNode) {
	wk.riders = riders
	flowRefRiders(riders)
	nodeRef(riders)
}

// newSkimWork creates a new skim work item with the provided values.
func (s Skimmer[T]) newSkimWork(wv *waveImpl, value T, err error) *skimWork[T] {
	wk := s.workPool.Get()
	wk.Init(s.workPool, wv, s.handler, value, err)
	wk.reg, wk.pc = s.reg, s.pc
	return wk
}

// countSkim implements boundSkimWork.
func (wk *skimWork[T]) countSkim() {
	if !wk.counted {
		wk.counted = true
		if wk.body != nil {
			refMeta(wk.body) // it may be on the submit's stack only (ctxMeta.stack)
			wk.body.skims.pending.Add(1)
		}
		wk.wave.scope.unskimmed.enter()
	}
}

// uncountSkim takes the value out of its scope's unskimmed count, once: a
// pump took it (its handler starts) or it is freed unrun.
func (wk *skimWork[T]) uncountSkim() {
	if wk.counted {
		wk.counted = false
		wk.wave.scope.unskimmed.leave()
		if body := wk.body; body != nil {
			wk.body = nil
			body.skims.taken()
			unrefMeta(body)
		}
	}
}

func (wk *skimWork[T]) Init(
	pool *omnipool.Pool[skimWork[T]],
	wv *waveImpl,
	handler Handler[T],
	value T,
	err error,
) {
	wk.poolWork.Init(wv)
	wk.wave = wv
	wk.pool = pool
	wk.handler = handler
	wk.value = value
	wk.err = err
}

func (wk *skimWork[T]) Execute(ctx context.Context, ex workq.Execution) error {
	traceRegion := "skimWork.Execute"
	defer trace.StartRegion(ctx, traceRegion).End()
	trace.Logf(ctx, traceRegion, "%v", wk)

	// The scope's cancel frees every value whose handler has not started
	// (CANCEL FREES ALL QUEUED WORK, PN 2026-10-22); a freed value adds no
	// error. The check reads the scope's cancel, not the pump's ctx, which
	// says only when the pump stops.
	if wk.wave.scope.ctx.Err() != nil {
		wk.uncountSkim()
		ex.Starting()
		return nil
	}
	wk.uncountSkim() // the pump has taken the value
	ex.Starting()
	// The drive is the scope's: its meta may bind another wave of the scope
	// (a drain's target, or the default wave).
	driveMeta, ok := metaFromContext(ctx)
	if !ok || driveMeta.wave == nil || driveMeta.wave.scope != wk.wave.scope {
		panic("streampool: skim handler driven outside its scope")
	}
	// After Starting: the pump then counts as absent, so units reserved for a
	// submit that it is waiting for can be recalled for this.
	driveMeta.bracket.unpark(ctx)

	// The handler runs under a PER-ITEM child meta of the drive meta
	// (docs/decisions/driver-contexts.md, "Skim handlers get a per-item child
	// context") rather than overriding the drive meta's riders in place — the
	// drive meta is ref'd-lifetime immutable, and an in-place override would
	// misdeliver: a rider-free item skimmed after a rider-carrying one would
	// read the previous item's — possibly already recycled — chain instead of
	// the drive's.
	//
	// parent = the drive meta, a SYNCHRONOUS derivation, not a permitRoot: the
	// handler runs on the drive goroutine, so the permit
	// walk must see through to the drive. riders = the item's chain (the CP-F7
	// nearest-wins continuation, now structural), or the drive's own for a
	// rider-free item — per item, correctly. No rider refs are taken here: the
	// item chain is held by wk's submit-time refs until Free, the drive chain by
	// the drive, and both cover the handler's synchronous extent; handler
	// dispatches take their own refs on borrow. exEnv is shared with the drive
	// like any derived skim meta (ownsExEnv stays false).
	meta := newSealedCtxMeta()
	meta.wave = wk.wave
	meta.ctxType = skimContext
	meta.reg = wk.reg
	meta.pumpHandler = true
	meta.parent = driveMeta
	refMeta(driveMeta)
	meta.executionEnvironment = driveMeta.executionEnvironment
	if wk.riders != nil {
		meta.riders = wk.riders
	} else {
		meta.inheritFlow(driveMeta)
	}
	ctx = metaCtxPool.WithValue(ctx, meta)
	meta.selfCtx = ctx
	// The owner ref transfers to the work item: Free passes the meta as the
	// last carrier of any fire its rider release triggers, then drops it.
	// Async work dispatched from the handler keeps the meta (and, via the
	// cascade, the drive meta) alive through its own parent ref.
	wk.itemMeta = meta
	err := wk.handler.Handle(ctx, wk.value, wk.err)
	if err != nil && wk.pc != 0 {
		err = newHandlerError(ctx, wk.pc, err)
	}
	return err
}

func (wk *skimWork[T]) Free() {
	traceRegion := "skimWork.Free"
	defer trace.StartRegion(context.Background(), traceRegion).End()
	trace.Logf(context.Background(), traceRegion, "%v", wk)

	// Release the producing item's rider refs captured at submit (CP-F7). A release
	// that ends a follow-up's flow dispatches a wave-rooted fire whose last
	// carrier is the item — its continuation context is the handler's per-item
	// meta (alive here on the owner ref Execute transferred; nil if the work
	// never executed). Do it while wk.wave is still valid, before the recycle.
	//nolint:contextcheck // a fire dispatched here roots at the scheduler ctx by design
	carrier := wk.itemMeta
	if carrier == nil {
		carrier = wk.submitMeta
	}
	if carrier.riders != wk.riders && wk.riders.hasFollowUps() {
		// An accumulate has the flow of its instance only while it runs. The fire
		// continues what was submitted.
		_, carrier = newBorrowedMeta(wk.wave.scope.ctx, carrier.parent, wk.wave, carrier.ctxType)
		carrier.riders = wk.riders
		defer unrefMeta(carrier)
	}
	wk.uncountSkim() // freed unrun
	flowUnrefRiders(wk.riders, wk.wave, carrier)
	nodeUnref(wk.riders)
	wk.riders = nil
	unrefMeta(wk.itemMeta)
	wk.itemMeta = nil
	wk.reg, wk.pc = nil, 0
	unrefMeta(wk.submitMeta)
	wk.submitMeta = nil
	wk.Close(wk.wave)
	wk.pool.Release(wk)
}

// submit creates skim work and puts it on the target wave's queue. The target
// wave is read from meta.wave (the resolved dispatch target the meta was
// minted for). A value from a skim handler goes on the queue without a wait. A
// value from another body also does, unless the gate is closed and the body has
// one on the queue: then the body waits until a pump takes one ([bodySkims]). A
// top-level submit goes through the dispatch seam like every other op: it pumps
// the wave, then posts.
//
//nolint:contextcheck // background context used only for tracing
func (s Skimmer[T]) submit(
	ctx context.Context,
	meta *ctxMeta,
	value T,
	err error,
	deadline time.Time,
) (bool, error) {
	wv := meta.wave // synchronous dispatch: the meta's wave is pinned by the dispatch
	skimWork := s.newSkimWork(wv, value, err)
	skimWork.captureRiders(meta.riders)
	refMeta(meta)
	skimWork.submitMeta = meta
	inHandler := meta.inPumpHandler()
	if meta.IsTopLevel() && !inHandler {
		return meta.ExecuteNowOrQueue(ctx, wv.newSkimPostWork(skimWork), s.reg, deadline)
	}
	body := meta.skimBody()
	if _, rs := meta.party(); wv.scope == rs {
		skimWork.body = body // see bodySkims
	}
	g := meta.gate(s.reg, (*skimPostWork)(nil))
	// A handler on a pump may not wait. Its value goes on the queue at once, and
	// not to a rest at the gate, so that the values of one handler keep their
	// order (docs/plan/serial-order.md); the count holds back new submits.
	if g.holdsSkim(body) && !inHandler {
		lp := newLazyPark(meta)
		defer lp.end(ctx)
		if err := g.waitTaken(ctx, body, lp, deadline); err != nil {
			skimWork.Free()
			if err == errExpired { //nolint:errorlint // a sentinel that is never wrapped
				err = nil
			}
			return false, causeOf(ctx, err)
		}
	}
	wv.acceptSkim(skimWork)
	return true, nil
}
