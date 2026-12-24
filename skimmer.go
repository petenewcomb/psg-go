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
// it — a drain or TrySkim caller, or a Submit caller relieving the pool's
// backpressure. One value at a time per pumping goroutine; serialization
// across goroutines is the caller's. Task dispatch lives separately on
// [Launcher] — a Skimmer never runs tasks of its own.
//
// Thread-safety and copying: a Skimmer value is designed to be
// copied. All copies share the same skim function binding, so they
// can be passed by value to goroutines or stored in structures and
// used concurrently.
type Skimmer[T any] struct {
	wave    Wave
	handler Handler[T]
	// bindings are the limiters every handler run acquires from (see [bindings]).
	bindings bindings[T]
	workPool *omnipool.Pool[skimWork[T]]
	// reg is the op's backpressure domain (see [Regulator]); nil for the
	// framework's internal sinks, which are not regulated.
	reg *Regulator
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
	opts ...Option,
) Skimmer[T] {
	if handler == nil {
		panic("handler must be non-nil")
	}
	return Skimmer[T]{
		handler:  handler,
		workPool: omnipool.For[skimWork[T]](),
		reg:      resolveRegulator(opts),
	}
}

// In returns a copy of the Skimmer bound to wave, so its dispatches place
// work in wave instead of the ambient (body-ctx) wave. Use at top level (no
// ambient wave) or to redirect work into another wave.
func (s Skimmer[T]) In(wave Wave) Skimmer[T] {
	s.wave = wave
	return s
}

// WithLimits returns a copy of the Skimmer bound to the given plain [Limiter]s, so each
// handler run acquires a weight-1 permit from every one of them before it runs. The
// zero-value (unlimited) Limiter is ignored.
//
// Several limiters (across any mix of the binder methods) AND-compose: every handler run
// acquires all of them jointly, in the canonical global acquisition order, deadlock-free.
// A duplicate limiter panics. A handler that misses waits in its wave's queue, so a
// skim backlog behind a limiter is drained by the wave's parking drives, not by the
// submitter's yield.
func (s Skimmer[T]) WithLimits(limiters ...Limiter) Skimmer[T] {
	s.bindings = s.bindings.addLimiters(limiters...)
	return s
}

// WithWeightLimits returns a copy of the Skimmer bound to the given [WeightLimiter]
// bindings, so each handler run acquires a permit of weight weigh(value) from the
// weighted limiter. See [Skimmer.WithLimits] for the plain case and joint
// AND-composition.
func (s Skimmer[T]) WithWeightLimits(wls ...WeightLimiter[T]) Skimmer[T] {
	s.bindings = s.bindings.addWeightLimiters(wls...)
	return s
}

// WithLimiterSet returns a copy of the Skimmer bound to every plain limiter in the
// canonicalized [LimiterSet]. See [Skimmer.WithLimits].
func (s Skimmer[T]) WithLimiterSet(ls LimiterSet) Skimmer[T] {
	s.bindings = s.bindings.addLimiterSet(ls)
	return s
}

// WithWeightLimiterSet returns a copy of the Skimmer bound to every weighted binding in
// the canonicalized [WeightLimiterSet]. See [Skimmer.WithWeightLimits].
func (s Skimmer[T]) WithWeightLimiterSet(ls WeightLimiterSet[T]) Skimmer[T] {
	s.bindings = s.bindings.addWeightLimiterSet(ls)
	return s
}

// NewFnSkimmer creates a Skimmer from a closure-based handler for
// drain-time dispatch. Convenience wrapper for
// `NewSkimmer(NewHandler(handle))`. T is inferred from handle's value
// parameter. Wave-agnostic; see [NewSkimmer] and [Skimmer.In].
func NewFnSkimmer[T any](
	handle func(ctx context.Context, value T, err error) error,
	opts ...Option,
) Skimmer[T] {
	var buf [4]Option
	return NewSkimmer(NewHandler(handle), withCallerSkip(&buf, opts)...)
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
func NewErrSkimmer(handle func(ctx context.Context, err error) error, opts ...Option) ErrSkimmer {
	var buf [4]Option
	return NewSkimmer(NewErrHandler(handle), withCallerSkip(&buf, opts)...)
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

// Submit posts a value to the Skimmer's queue for later dispatch
// by a pump of the bound Wave's pool. Sugar for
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
// for later dispatch by a pump of the bound Wave's pool. The pair
// is forwarded to the skim handler as-is; sinks that genuinely
// want both halves of a Go result tuple use this form.
func (s Skimmer[T]) SubmitResult(
	ctx context.Context,
	value T,
	err error,
) error {
	traceRegion := "Skimmer.SubmitResult"
	defer trace.StartRegion(ctx, traceRegion).End()

	src, srcErr := pinSource(ctx)
	if srcErr != nil {
		return srcErr
	}
	defer unrefMeta(src)
	target, ok := resolveWave(s.wave, ctx)
	if !ok {
		return ErrWaveDone // bound wave has drained and recycled
	}
	defer wavePool.Release(target)
	if err := target.vetPool(); err != nil {
		return err
	}
	// Mint-or-reuse a meta: in-body submits reuse the ambient body meta; a top-level
	// op.In(wave).Submit from a bare ctx mints a fresh top-level meta (and a
	// cross-wave submit redirects into target, recording the source as parent). No
	// ctx-type restriction — a value may be submitted to a skimmer from anywhere.
	ctx, meta, owned := target.topLevelCtxMeta(ctx, skimContext, func(contextType) {})
	target.vetAdd(meta)
	if owned {
		// The submit uses the minted meta only synchronously (skimWork captures
		// riders by value with its own refs; nothing retains the meta), so the
		// dispatch releases it — recycling rides the unrefMeta cascade.
		defer releaseTopLevelContext(ctx)
	}

	return s.submit(ctx, meta, value, err)
}

// TrySubmit attempts to Submit without blocking past deadline.
// Sugar for TrySubmitResult(ctx, deadline, value, nil).
func (s Skimmer[T]) TrySubmit(
	ctx context.Context,
	deadline time.Time,
	value T,
) (bool, error) {
	return s.TrySubmitResult(ctx, deadline, value, nil)
}

// TrySubmitErr attempts to SubmitErr without blocking past
// deadline. Sugar for TrySubmitResult(ctx, deadline, *new(T), err).
func (s Skimmer[T]) TrySubmitErr(
	ctx context.Context,
	deadline time.Time,
	err error,
) (bool, error) {
	var zero T
	return s.TrySubmitResult(ctx, deadline, zero, err)
}

// TrySubmitResult attempts to SubmitResult without blocking past
// deadline. See [Skimmer.TrySubmit] for return semantics.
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
	target, ok := resolveWave(s.wave, ctx)
	if !ok {
		return false, ErrWaveDone // bound wave has drained and recycled
	}
	defer wavePool.Release(target)
	if err := target.vetPool(); err != nil {
		return false, err
	}
	// Mint-or-reuse a meta: in-body submits reuse the ambient body meta; a top-level
	// op.In(wave).Submit from a bare ctx mints a fresh top-level meta (and a
	// cross-wave submit redirects into target, recording the source as parent). No
	// ctx-type restriction — a value may be submitted to a skimmer from anywhere.
	ctx, meta, owned := target.topLevelCtxMeta(ctx, skimContext, func(contextType) {})
	target.vetAdd(meta)
	if owned {
		// The submit uses the minted meta only synchronously (see SubmitResult).
		defer releaseTopLevelContext(ctx)
	}

	return s.trySubmit(ctx, meta, value, err, deadline)
}

// boundSkimWork interface allows type erasure for skimWork instances
type boundSkimWork interface {
	workq.Work
	// countSkim puts the value in its pool's unskimmed count, once, just
	// before its accept.
	countSkim()
}

type skimWork[T any] struct {
	poolWork
	// counted marks the value as in its pool's unskimmed count.
	counted bool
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
	// submitMeta is the meta the item was submitted under, pinned from the
	// submit to Free: the item's context before its handler runs, from which
	// it captured its riders. Free passes it as the LAST CARRIER when the
	// item is freed without executing (PN 2026-11-30: work that did not run
	// still has a context, and its fire continues it).
	submitMeta *ctxMeta
	// h is the joint limiter hold of a gated handler (nil for an ungated
	// skimmer): reserved at the gate in Execute under the driving pump's
	// controller, claimed inline right before the handler, released right
	// after it (Free is the backstop for a handler that never ran).
	h *heldPermit
	// anchor is the hold's account anchor. A registered demand must survive a
	// postpone, and a postponed item may be retried by a different pump, so the
	// anchor cannot be the per-item meta (a synchronous child of the drive that
	// runs the handler); it is a drive-less permit root the item owns, settled
	// at Free. nil for an ungated skimmer.
	anchor *ctxMeta
}

// captureRiders records the producing item's rider chain and takes the carrier
// refs (node + instance) that hold it alive from submit until Free — overlapping
// the item's own refs, so the chain never transits unreferenced.
func (wk *skimWork[T]) captureRiders(riders *flowRiderNode) {
	wk.riders = riders
	flowRefRiders(riders)
	nodeRef(riders)
}

// newSkimWork creates a new skim work item with the provided values. For a
// gated skimmer it also builds the joint hold and the anchor the hold's
// registrations open their accounts on.
func (s Skimmer[T]) newSkimWork(wv *waveImpl, value T, err error) *skimWork[T] {
	h := s.bindings.hold(value) // calls the user's weigh function: before the work counts in the wave
	wk := s.workPool.Get()
	wk.Init(s.workPool, wv, s.handler, value, err)
	wk.reg = s.reg
	if wk.h = h; h != nil {
		wk.anchor = newSkimAnchorMeta(wv)
		wk.h.anchorTo(wk.anchor)
	}
	return wk
}

// newSkimAnchorMeta builds the account anchor of a gated skim item: a meta
// that carries no context and runs no body, whose only role is to hold the
// item's per-pool accounts (permits.AccountList) from the first registration
// until the item's Free settles them. A permit root, so no walk crosses it;
// wave-stamped so an account settling here is attributed like a body's.
func newSkimAnchorMeta(wv *waveImpl) *ctxMeta {
	m := bodyMetaPool.Get()
	m.wave = wv
	m.ctxType = skimContext
	m.permitRoot = true
	return m
}

// countSkim implements boundSkimWork.
func (wk *skimWork[T]) countSkim() {
	if !wk.counted {
		wk.counted = true
		wk.wave.scope.unskimmed.enter()
	}
}

// uncountSkim takes the value out of its pool's unskimmed count, once: a
// pump took it (its handler starts) or it is freed unrun.
func (wk *skimWork[T]) uncountSkim() {
	if wk.counted {
		wk.counted = false
		wk.wave.scope.unskimmed.leave()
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

	// The pool's cancel frees every value whose handler has not started
	// (CANCEL FREES ALL QUEUED WORK, PN 2026-10-22); a freed value adds no
	// error. The check reads the pool's cancel, not the pump's ctx, which
	// says only when the pump stops.
	if wk.wave.scope.ctx.Err() != nil {
		wk.uncountSkim()
		ex.Starting()
		return nil
	}
	if wk.h != nil {
		// The permit gate, on the pump: a miss postpones the item on this
		// wave's queue with the demand's attendant armed to the queue's relay,
		// so a completion wake re-drives a parked pump; the yield's poll
		// returns past it and a parking drive waits for it.
		held, err := wk.h.acquireJoint(ctx, ex, wk.wave)
		if err != nil || !held {
			return err
		}
	}
	wk.uncountSkim() // the pump has taken the value
	ex.Starting()
	if wk.h != nil && !wk.h.claim(wk.wave.scope.waitCtx(ctx)) {
		// The run-boundary claim, inline on the pump (see taskWork.run): a
		// miss blocks on the claimant queue; the pool's cancel skips the
		// handler and the unit fails via the freed-without-executing path
		// (Free).
		return nil
	}
	// The drive is the pool's: its meta may bind another wave of the pool
	// (a drain's target, or the default wave).
	driveMeta, ok := metaFromContext(ctx)
	if !ok || driveMeta.wave == nil || driveMeta.wave.scope != wk.wave.scope {
		panic("streampool: skim handler driven outside its pool")
	}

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
	// the drive scope, and both cover the handler's synchronous extent; handler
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
		meta.riders = driveMeta.riders
	}
	ctx = metaCtxPool.WithValue(ctx, meta)
	meta.selfCtx = ctx
	// The owner ref transfers to the work item: Free passes the meta as the
	// last carrier of any fire its rider release triggers, then drops it.
	// Async work dispatched from the handler keeps the meta (and, via the
	// cascade, the drive meta) alive through its own parent ref.
	wk.itemMeta = meta
	if wk.h != nil {
		// The handler's hold is stamped on its per-item meta, above the
		// drive's chain, whose own handle (a body's) the drive's bracket
		// parked before this handler — every skim brackets, before its wait
		// or at its first handler — so the bracket walk's stop-at-first is
		// sound here.
		meta.held = wk.h
	}

	err := wk.handler.Handle(ctx, wk.value, wk.err)
	if wk.h != nil {
		// Released at the handler's end, so in-use ⇒ genuinely executing
		// stays exact; Free's release is the idempotent backstop.
		wk.h.release()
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
	wk.uncountSkim() // freed unrun
	flowUnrefRiders(wk.riders, wk.wave, carrier)
	nodeUnref(wk.riders)
	wk.riders = nil
	unrefMeta(wk.itemMeta)
	wk.itemMeta = nil
	wk.reg = nil
	unrefMeta(wk.submitMeta)
	wk.submitMeta = nil
	if wk.h != nil {
		// Normal completion already released (Execute); this is the idempotent
		// backstop for an item freed without executing (a gate refusal, a
		// cancelled claim, teardown) — a held permit is given back, a
		// never-acquired handle no-ops. Then the anchor settles whatever
		// accounts the hold opened, as a body's exit does, and recycles.
		wk.h.free()
		wk.h = nil
		wk.anchor.accounts.CloseAndSettle()
		unrefMeta(wk.anchor)
		wk.anchor = nil
	}

	wk.Close(wk.wave)
	wk.pool.Release(wk)
}

// submit creates skim work and puts it on the target wave's queue. The target
// wave is read from meta.wave (the resolved dispatch target the meta was
// minted for). A nested submit — from a body or handler already admitted to
// the wave — accepts directly: its result always lands, and the pump ahead
// of every top-level admission is the backpressure instead. A top-level
// submit goes through the dispatch seam like every other op: it pumps the
// wave, then posts.
//
//nolint:contextcheck // background context used only for tracing
func (s Skimmer[T]) submit(
	ctx context.Context,
	meta *ctxMeta,
	value T,
	err error,
) error {
	wv := meta.wave // synchronous dispatch: the meta's wave is pinned by the dispatch
	skimWork := s.newSkimWork(wv, value, err)
	skimWork.captureRiders(meta.riders)
	refMeta(meta)
	skimWork.submitMeta = meta
	if !meta.IsTopLevel() {
		if meta.gate(s.reg, (*skimPostWork)(nil)).member(nil) == nil {
			wv.acceptSkim(skimWork)
			return nil
		}
		// The skimmer's Regulator gate is closed: wait (a body) or rest (a
		// pump in a handler) before the item is accepted.
		return meta.ExecuteNowOrQueue(ctx, wv.newSkimPostWork(skimWork), s.reg)
	}
	return meta.ExecuteNowOrQueue(ctx, wv.newSkimPostWork(skimWork), s.reg)
}

// trySubmit is submit's non-blocking form. A top-level one reports "cannot"
// when the wave's gate or the skimmer's Regulator gate is closed; a nested
// one reports "cannot" when the Regulator gate is closed, except from a
// pump inside a handler, whose item rests at the gate.
//
//nolint:contextcheck // background context used only for tracing
func (s Skimmer[T]) trySubmit(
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
	if !meta.IsTopLevel() {
		switch {
		case meta.gate(s.reg, (*skimPostWork)(nil)).member(nil) == nil:
			wv.acceptSkim(skimWork)
			return true, nil
		case meta.inPumpHandler():
			err := meta.ExecuteNowOrQueue(ctx, wv.newSkimPostWork(skimWork), s.reg)
			return err == nil, err
		default:
			skimWork.Free()
			return false, nil
		}
	}
	postWork := wv.newSkimPostWork(skimWork)
	return meta.TryExecuteNow(ctx, deadline, postWork, s.reg)
}
