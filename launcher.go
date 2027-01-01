// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"fmt"
	"time"

	"github.com/petenewcomb/streampool/internal/omnipool"
	"github.com/petenewcomb/streampool/internal/trace"
	"github.com/petenewcomb/streampool/internal/workq"
)

// Launcher[T] dispatches a [Handler[T]] onto a [Wave]'s
// underlying worker pool. Each dispatch (Submit / Start /
// TrySubmit / TryStart) invokes Handle once on a worker goroutine.
// Result delivery is the handler's responsibility — the body calls
// Submit on whatever downstream sinks it captures. If Handle
// returns a non-nil error, the framework routes it through an
// internal sink so it surfaces via the Wave's drain.
//
// For the no-arg case (T = struct{}), wrap a func(ctx) error in
// [Task] and dispatch via [Launcher.Start]. For the err-
// receiving void case, wrap a func(ctx, err) error in
// [ErrHandler]. For arity > 1, define a struct holding the
// fields and use [Launcher][YourStruct].
//
// Concurrency limiting: pass [WithLimits] at construction time to
// bind a [Limiter] (e.g. via [NewSemaphore]) that caps the number
// of in-flight dispatches.
//
// Thread-safety and copying: a Launcher value is designed to be
// copied. All copies share the same handler binding, limiter (if
// any), and internal error sink, so they can be passed by value or
// stored in structures and used concurrently.
type Launcher[T any] struct {
	wave    Wave
	handler Handler[T]
	// bindings are the limiters every task acquires from (see [bindings]).
	bindings bindings[T]
	errSink  ErrSkimmer
	workPool *omnipool.Pool[launcherWork[T]]
	// reg is the op's backpressure domain (see [Regulator]).
	reg *Regulator
	// pc is where the op was made (see [HandlerError]).
	pc uintptr
}

// NewLauncher creates a Launcher for handler. The op is wave-agnostic:
// each dispatch resolves the target wave from the ambient body ctx, or
// bind one explicitly with [Launcher.In] (required at top level, where
// there is no ambient wave). Chain [Launcher.WithLimits] (plain) or
// [Launcher.WithWeightLimits] (weighted) to throttle dispatch.
//
// The framework manages an internal error sink that surfaces
// unexpected errors returned by Handle through the dispatching
// Wave's drain.
//
// opts set the op's [Regulator]: by default the one of this call's site;
// see [RegulatedBy] and [RegulatedAtCaller].
func NewLauncher[T any](handler Handler[T], opts ...RegulationOption) Launcher[T] {
	reg, pc := resolveSite(opts)
	return newLauncher(handler, reg, pc)
}

func newLauncher[T any](handler Handler[T], reg *Regulator, pc uintptr) Launcher[T] {
	if handler == nil {
		panic("handler must be non-nil")
	}
	return Launcher[T]{
		handler:  handler,
		errSink:  newTaskErrSink(),
		workPool: omnipool.For[launcherWork[T]](),
		reg:      reg,
		pc:       pc,
	}
}

// WithLimits returns a copy of the Launcher bound to the given plain [Limiter]s (the
// In(wave) copy-with-modification pattern), so each dispatch acquires a weight-1 permit
// from each before the work runs. Bind a weight-capable limiter instead with
// [Launcher.WithWeightLimits].
//
// Several limiters (across any mix of the binder methods) AND-compose: every dispatch
// acquires all of them jointly, in the canonical global acquisition order, deadlock-free.
// A duplicate limiter panics.
func (lc Launcher[T]) WithLimits(limiters ...Limiter) Launcher[T] {
	lc.bindings = lc.bindings.addLimiters(limiters...)
	return lc
}

// WithWeightLimits returns a copy of the Launcher bound to the given [WeightLimiter]
// bindings, so each dispatch acquires a permit of weight weigh(value) from the weighted
// limiter. See [Launcher.WithLimits] for the plain case and joint AND-composition.
func (lc Launcher[T]) WithWeightLimits(wls ...WeightLimiter[T]) Launcher[T] {
	lc.bindings = lc.bindings.addWeightLimiters(wls...)
	return lc
}

// WithLimiterSet returns a copy of the Launcher bound to every plain limiter in the
// canonicalized [LimiterSet]. See [Launcher.WithLimits].
func (lc Launcher[T]) WithLimiterSet(s LimiterSet) Launcher[T] {
	lc.bindings = lc.bindings.addLimiterSet(s)
	return lc
}

// WithWeightLimiterSet returns a copy of the Launcher bound to every weighted binding in
// the canonicalized [WeightLimiterSet]. See [Launcher.WithWeightLimits].
func (lc Launcher[T]) WithWeightLimiterSet(s WeightLimiterSet[T]) Launcher[T] {
	lc.bindings = lc.bindings.addWeightLimiterSet(s)
	return lc
}

// In returns a copy of the Launcher bound to wave, so its dispatches place
// work in wave instead of the ambient (body-ctx) wave. Use at top level (no
// ambient wave) or to redirect work into another wave.
func (lc Launcher[T]) In(wave Wave) Launcher[T] {
	lc.wave = wave
	return lc
}

// InDefaultWave is [Launcher.In] for the default wave of ctx's scope (see [Run]), which is
// where an op without a wave submits to at the scope's top level. It panics if ctx has no
// scope. In a follow-up the scope is the one where that was registered.
func (lc Launcher[T]) InDefaultWave(ctx context.Context) Launcher[T] {
	return lc.In(defaultWaveOf(ctx))
}

// PC returns the program counter of the New* call that made the op, moved by
// [RegulatedAtCaller]. The place in the code is part of what an op is: the ops made there,
// such as in a loop, have one PC, and one [Regulator] unless they are given another. So do
// the copies from In and similar methods. A [HandlerError] says with it which op it is of:
//
//	if he.OpPC == upload.PC() {
//
// See [runtime.CallersFrames] for its file and
// line.
func (lc Launcher[T]) PC() uintptr { return lc.pc }

// NewFnLauncher creates a Launcher from a closure-based handler.
// Convenience wrapper for `NewLauncher(NewHandler(handle))`.
// T is inferred from handle's value parameter, sparing the user the
// [T] annotation. Wave-agnostic; see [NewLauncher] and [Launcher.In].
func NewFnLauncher[T any](
	handle func(ctx context.Context, value T, err error) error,
	opts ...RegulationOption,
) Launcher[T] {
	reg, pc := resolveSite(opts)
	return newLauncher(NewHandler(handle), reg, pc)
}

// TaskLauncher is the [Launcher][struct{}] case — a launcher for
// no-arg task bodies (typically constructed via [NewTaskLauncher],
// which pairs with the [Task] / [TaskFunc] no-input adapter).
type TaskLauncher = Launcher[struct{}]

// NewTaskLauncher creates a Launcher for a no-arg task body. Convenience
// wrapper for `NewLauncher(NewTask(task))`. Wave-agnostic; see
// [NewLauncher] and [Launcher.In].
func NewTaskLauncher(task func(ctx context.Context) error, opts ...RegulationOption) TaskLauncher {
	reg, pc := resolveSite(opts)
	return newLauncher(NewTask(task), reg, pc)
}

// ErrLauncher is the [Launcher][struct{}] case viewed as an err
// sink — same underlying type as [TaskLauncher], named for intent.
// Typically constructed via [NewErrLauncher], which pairs with the
// [ErrHandler] / [ErrHandlerFunc] err-receiving adapter.
type ErrLauncher = Launcher[struct{}]

// NewErrLauncher creates a Launcher for an err-receiving handler.
// Convenience wrapper for `NewLauncher(NewErrHandler(handle))`.
// Wave-agnostic; see [NewLauncher] and [Launcher.In].
func NewErrLauncher(handle func(ctx context.Context, err error) error, opts ...RegulationOption) ErrLauncher {
	reg, pc := resolveSite(opts)
	return newLauncher(NewErrHandler(handle), reg, pc)
}

// Submit dispatches Handle(ctx, value, nil) on the bound Wave's
// worker pool. Sugar for SubmitResult(ctx, value, nil).
//
// Before launching, Submit applies backpressure by skimming some
// already-completed work. If a Limiter is at its concurrency limit,
// Submit blocks until a slot becomes available. The ctx may be used
// to cancel both skimming and launch; only the ctx associated with
// the Wave's Wave is passed to Handle. A body that submits into
// another wave holds none of its own permits while Submit runs; see
// [Limiter].
//
// Returns a non-nil error if the ctx is canceled (the cancellation's
// cause) or if a skim function returns an error. If the returned error
// is non-nil, the handler will not have been invoked. An error of a skim
// function is a [HandlerError], and Submit can then be called again.
//
// From inside a body, Submit into the body's own wave, or into a wave
// the body's work descends from, never skims. If a Limiter is at its
// concurrency limit, the body waits until its work is admitted, as at top
// level. It holds none of its own permits meanwhile, so a body that
// submits to the limiter it runs under does not deadlock. That wait ends early if the ctx is canceled, and Submit
// then returns the cancellation's cause. The framework recognizes a body's
// Submit by its ctx, which must descend from the ctx passed to the
// body; an unrelated ctx makes the call a top-level Submit.
func (lc Launcher[T]) Submit(ctx context.Context, value T) error {
	return lc.SubmitResult(ctx, value, nil)
}

// SubmitErr dispatches Handle(ctx, *new(T), err) on the bound
// Wave's worker pool. Sugar for SubmitResult(ctx, *new(T), err).
// Meaningful primarily when T = struct{} (the err-sink pattern,
// typically paired with [ErrHandler]); for other T, the
// handler receives the type's zero value alongside the err.
func (lc Launcher[T]) SubmitErr(ctx context.Context, err error) error {
	var zero T
	return lc.SubmitResult(ctx, zero, err)
}

// SubmitResult dispatches Handle(ctx, value, err) on the bound
// Wave's worker pool. The (value, err) pair is forwarded to the
// handler as-is; sinks that genuinely want both halves of a Go
// result tuple use this form. See [Launcher.Submit] for backpressure
// and ctx behavior.
func (lc Launcher[T]) SubmitResult(ctx context.Context, value T, err error) error {
	traceRegion := "Launcher.SubmitResult"
	defer trace.StartRegion(ctx, traceRegion).End()
	_, derr := lc.dispatch(ctx, Forever, value, err)
	return derr
}

// TrySubmit is Submit that waits no longer than deadline (see [Forever]).
// Sugar for TrySubmitResult(ctx, deadline, value, nil).
func (lc Launcher[T]) TrySubmit(ctx context.Context, deadline time.Time, value T) (bool, error) {
	return lc.TrySubmitResult(ctx, deadline, value, nil)
}

// TrySubmitErr is SubmitErr that waits no longer than deadline.
// Sugar for TrySubmitResult(ctx, deadline, *new(T), err).
func (lc Launcher[T]) TrySubmitErr(ctx context.Context, deadline time.Time, err error) (bool, error) {
	var zero T
	return lc.TrySubmitResult(ctx, deadline, zero, err)
}

// TrySubmitResult is SubmitResult that waits no longer than deadline. It
// returns (true, nil) if the work was admitted, (false, nil) if it could
// not be before the deadline, and an error for any other failure. See
// [Forever] for the rules.
func (lc Launcher[T]) TrySubmitResult(ctx context.Context, deadline time.Time, value T, err error) (bool, error) {
	traceRegion := "Launcher.TrySubmitResult"
	defer trace.StartRegion(ctx, traceRegion).End()
	return lc.dispatch(ctx, deadline, value, err)
}

// Start is sugar for Submit(ctx, *new(T)). Meaningful primarily
// when T's zero value is conventional (T = struct{} with a [Task]
// handler is the common case); for other T, Start dispatches with
// the type's zero value.
func (lc Launcher[T]) Start(ctx context.Context) error {
	var zero T
	return lc.Submit(ctx, zero)
}

// TryStart is sugar for TrySubmit(ctx, deadline, *new(T)). See
// [Launcher.Start] and [Launcher.TrySubmit].
func (lc Launcher[T]) TryStart(ctx context.Context, deadline time.Time) (bool, error) {
	var zero T
	return lc.TrySubmit(ctx, deadline, zero)
}

//nolint:contextcheck // background context used only for tracing
func (lc Launcher[T]) dispatch(
	ctx context.Context, deadline time.Time, value T, callerErr error,
) (bool, error) {
	src, srcErr := pinSource(ctx)
	if srcErr != nil {
		return false, srcErr
	}
	defer unrefMeta(src)
	wv, pinned, ok := resolveWave(lc.wave, ctx)
	if !ok {
		return false, ErrWaveDone // the bound wave has drained
	}
	defer wv.releaseResolved(pinned)
	if err := wv.vetScope(); err != nil {
		return false, err
	}
	// The task body descends from the caller's ctx, not from the meta-stamped ctx that
	// vetStart returns, so it does not keep this dispatch's meta alive. The meta-stamped
	// ctx adds no cancellation.
	srcCtx := ctx
	ctx, meta, owned := vetStart(ctx, wv)
	if owned {
		// The body is rooted at srcCtx (above), not this meta-stamped ctx, so the meta
		// is used only for this synchronous dispatch and can be recycled afterward.
		// Deferred BEFORE meta.Unlock so it runs AFTER it (LIFO).
		defer releaseTopLevelContext(ctx)
	}
	work := lc.newScatterWork(srcCtx, wv, value, callerErr)
	return meta.ExecuteNowOrQueue(ctx, work, lc.reg, deadline)
}

//nolint:contextcheck // submitCtx is the body-ctx borrow source threaded to newTaskWork, not a propagated arg
func (lc Launcher[T]) newScatterWork(
	submitCtx context.Context, wv *waveImpl, value T, callerErr error,
) workq.Work {
	inner := lc.newTask(wv, value, callerErr)
	h := lc.bindings.hold(value)
	taskWork := wv.newTaskWork(submitCtx, inner, h, lc.reg)
	postWork := wv.newTaskPostWork(taskWork)
	if h != nil {
		return newLimiterScatterWork(wv, postWork, h)
	}
	return postWork
}

func (lc Launcher[T]) newTask(wv *waveImpl, value T, callerErr error) *launcherWork[T] {
	wk := lc.workPool.Get()
	wk.pool = lc.workPool
	wk.wave = wv
	wk.handler = lc.handler
	wk.value = value
	wk.callerErr = callerErr
	wk.errSink = lc.errSink
	wk.pc = lc.pc
	return wk
}

type launcherWork[T any] struct {
	pool      *omnipool.Pool[launcherWork[T]]
	wave      *waveImpl
	handler   Handler[T]
	value     T
	callerErr error
	errSink   ErrSkimmer
	pc        uintptr // of the op
}

func (wk *launcherWork[T]) Execute(ctx context.Context, completedFn func()) {
	const traceRegion = "launcherWork.Execute"
	defer trace.StartRegion(ctx, traceRegion).End()

	var err error = errHandleTerminated
	defer func() {
		if completedFn != nil {
			completedFn()
		}
		if err == nil {
			return
		}
		trace.Logf(ctx, traceRegion, "routing handler err=%v to errSink", err)
		err = newHandlerError(ctx, wk.pc, err)
		ctx2, meta := wk.wave.ctxMeta(ctx)
		_, intErr := wk.errSink.submit(ctx2, meta, struct{}{}, err, Forever)
		if intErr != nil && ctx2.Err() == nil {
			panic(fmt.Sprintf("unexpected non-cancelation error: %v", intErr))
		}
	}()

	trace.WithRegion(ctx, traceRegion+".handler", func() {
		err = wk.handler.Handle(ctx, wk.value, wk.callerErr)
	})
}

func (wk *launcherWork[T]) Free() {
	var zero T
	wk.value = zero
	wk.callerErr = nil
	wk.pool.Release(wk)
}

// newTaskErrSink returns an ErrSkimmer whose handler returns the
// input error as-is, surfacing unexpected handler errors via the
// Wave's drain.
func newTaskErrSink() ErrSkimmer {
	return newInternalSkimmer(NewErrHandler(func(_ context.Context, err error) error {
		return err
	}))
}

// vetStart resolves the meta for dispatching a handler into wv.
// A body may dispatch (Start/Submit) from ANY context, including a
// task body scattering into its own ambient wave: the permit gate postpones on a
// miss, so a body dispatching under its own held permit does not deadlock. The
// separate rules still apply — a dispatch into an ancestor wave is nested work
// ([waveImpl.ensureCtxMeta]), and a body still cannot Skim a wave it is part of.
// The bool return is topLevelCtxMeta's owned signal: true when a fresh top-level meta
// was minted (and so should be released after dispatch), false when an ambient meta
// was reused.
func vetStart(
	ctx context.Context,
	wv *waveImpl,
) (context.Context, *ctxMeta, bool) {
	return wv.topLevelCtxMeta(ctx, taskContext, func(contextType) {})
}
