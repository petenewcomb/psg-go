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
// internal sink so it surfaces via the Wave's SkimAll path.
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
}

// NewLauncher creates a Launcher for handler. The op is wave-agnostic:
// each dispatch resolves the target wave from the ambient body ctx, or
// bind one explicitly with [Launcher.In] (required at top level, where
// there is no ambient wave). Chain [Launcher.WithLimits] (plain) or
// [Launcher.WithWeightLimits] (weighted) to throttle dispatch.
//
// The framework manages an internal error sink that surfaces
// unexpected errors returned by Handle through the dispatching
// Wave's SkimAll path.
//
// opts set the op's [Regulator]: by default the one of this call's site;
// see [RegulatedBy] and [RegulatedAtCaller].
func NewLauncher[T any](handler Handler[T], opts ...Option) Launcher[T] {
	if handler == nil {
		panic("handler must be non-nil")
	}
	return Launcher[T]{
		handler:  handler,
		errSink:  newTaskErrSink(),
		workPool: omnipool.For[launcherWork[T]](),
		reg:      resolveRegulator(opts),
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

// NewFnLauncher creates a Launcher from a closure-based handler.
// Convenience wrapper for `NewLauncher(NewHandler(handle))`.
// T is inferred from handle's value parameter, sparing the user the
// [T] annotation. Wave-agnostic; see [NewLauncher] and [Launcher.In].
func NewFnLauncher[T any](
	handle func(ctx context.Context, value T, err error) error,
	opts ...Option,
) Launcher[T] {
	var buf [4]Option
	return NewLauncher(NewHandler(handle), withCallerSkip(&buf, opts)...)
}

// TaskLauncher is the [Launcher][struct{}] case — a launcher for
// no-arg task bodies (typically constructed via [NewTaskLauncher],
// which pairs with the [Task] / [TaskFunc] no-input adapter).
type TaskLauncher = Launcher[struct{}]

// NewTaskLauncher creates a Launcher for a no-arg task body. Convenience
// wrapper for `NewLauncher(NewTask(task))`. Wave-agnostic; see
// [NewLauncher] and [Launcher.In].
func NewTaskLauncher(task func(ctx context.Context) error, opts ...Option) TaskLauncher {
	var buf [4]Option
	return NewLauncher(NewTask(task), withCallerSkip(&buf, opts)...)
}

// ErrLauncher is the [Launcher][struct{}] case viewed as an err
// sink — same underlying type as [TaskLauncher], named for intent.
// Typically constructed via [NewErrLauncher], which pairs with the
// [ErrHandler] / [ErrHandlerFunc] err-receiving adapter.
type ErrLauncher = Launcher[struct{}]

// NewErrLauncher creates a Launcher for an err-receiving handler.
// Convenience wrapper for `NewLauncher(NewErrHandler(handle))`.
// Wave-agnostic; see [NewLauncher] and [Launcher.In].
func NewErrLauncher(handle func(ctx context.Context, err error) error, opts ...Option) ErrLauncher {
	var buf [4]Option
	return NewLauncher(NewErrHandler(handle), withCallerSkip(&buf, opts)...)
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
// Returns a non-nil error if the ctx is canceled or if a skim
// function returns an error. If the returned error is non-nil, the
// handler will not have been invoked.
//
// From inside a body, Submit into the body's own wave, or into a wave
// the body's work descends from, never skims. The work is dispatched at
// once; on a permit miss it waits at the limiter and runs when admitted.
// If other work already waits at that limiter, the body itself waits
// until its work is admitted, holding none of its own permits
// meanwhile, so a body that produces faster than the limiter admits is
// held back, and a body dispatching under its own held permit does not
// deadlock. That wait ends early if the ctx is canceled, and Submit
// then returns the ctx's error. The framework recognizes a body's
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
	_, derr := lc.dispatch(ctx, Forever, value, err, false)
	return derr
}

// TrySubmit attempts to Submit without blocking past deadline.
// Sugar for TrySubmitResult(ctx, deadline, value, nil).
func (lc Launcher[T]) TrySubmit(ctx context.Context, deadline time.Time, value T) (bool, error) {
	return lc.TrySubmitResult(ctx, deadline, value, nil)
}

// TrySubmitErr attempts to SubmitErr without blocking past deadline.
// Sugar for TrySubmitResult(ctx, deadline, *new(T), err).
func (lc Launcher[T]) TrySubmitErr(ctx context.Context, deadline time.Time, err error) (bool, error) {
	var zero T
	return lc.TrySubmitResult(ctx, deadline, zero, err)
}

// TrySubmitResult attempts to SubmitResult without blocking past
// deadline. Returns (true, nil) on success, (false, nil) if a
// [Limiter] held the dispatch back and the deadline expired before
// a permit became available, or (false, non-nil) for any other
// failure.
func (lc Launcher[T]) TrySubmitResult(ctx context.Context, deadline time.Time, value T, err error) (bool, error) {
	traceRegion := "Launcher.TrySubmitResult"
	defer trace.StartRegion(ctx, traceRegion).End()
	return lc.dispatch(ctx, deadline, value, err, true)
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
	ctx context.Context, deadline time.Time, value T, callerErr error, isTry bool,
) (bool, error) {
	wv, ok := resolveWave(lc.wave, ctx)
	if !ok {
		return false, ErrWaveDone // bound wave has drained and recycled
	}
	defer wavePool.Release(wv)
	// Borrow the task body from the ORIGINAL (caller) ctx, not the meta-stamped ctx
	// vetStart returns: the meta-stamped ctx is a fresh ctxpool child each dispatch, so
	// rooting the body there defeats ctxpool's per-source-ctx reuse (newChildPool +
	// AfterFunc + a fresh child every call). The caller ctx is stable across a batch, so
	// its child pool and body children recycle. Cancellation/meta/parent are unaffected:
	// the meta-stamped ctx adds no cancellation, the body meta is self-contained
	// (parent is a field), and metaFromContext resolves the nearest child either way.
	srcCtx := ctx
	ctx, meta, owned := vetStart(ctx, wv)
	if owned {
		// The body is rooted at srcCtx (above), not this meta-stamped ctx, so the meta
		// is used only for this synchronous dispatch and can be recycled afterward.
		// Deferred BEFORE meta.Unlock so it runs AFTER it (LIFO).
		defer releaseTopLevelContext(ctx)
	}
	meta.Lock()
	defer meta.Unlock()
	work := lc.newScatterWork(srcCtx, wv, deadline, value, callerErr)
	if isTry {
		ok, err := meta.TryExecuteNow(ctx, deadline, work, lc.reg)
		if !ok {
			work.Free()
		}
		return ok, err
	}
	err := meta.ExecuteNowOrQueue(ctx, work, lc.reg)
	return err == nil, err
}

//nolint:contextcheck // submitCtx is the body-ctx borrow source threaded to newTaskWork, not a propagated arg
func (lc Launcher[T]) newScatterWork(
	submitCtx context.Context, wv *waveImpl, deadline time.Time, value T, callerErr error,
) workq.Work {
	inner := lc.newTask(wv, value, callerErr)
	h := lc.bindings.hold(value)
	taskWork := wv.newTaskWork(submitCtx, inner, h, lc.reg)
	postWork := wv.newTaskPostWork(deadline, taskWork)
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
	return wk
}

type launcherWork[T any] struct {
	pool      *omnipool.Pool[launcherWork[T]]
	wave      *waveImpl
	handler   Handler[T]
	value     T
	callerErr error
	errSink   ErrSkimmer
}

func (wk *launcherWork[T]) Execute(ctx context.Context, completedFn func()) {
	const traceRegion = "launcherWork.Execute"
	defer trace.StartRegion(ctx, traceRegion).End()

	var err error = ErrTaskPanicked
	defer func() {
		if completedFn != nil {
			completedFn()
		}
		if err == nil {
			return
		}
		trace.Logf(ctx, traceRegion, "routing handler err=%v to errSink", err)
		ctx2, meta := wk.wave.ctxMeta(ctx)
		intErr := wk.errSink.submit(ctx2, meta, struct{}{}, err)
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
// Wave's SkimAll path.
func newTaskErrSink() ErrSkimmer {
	return newInternalSkimmer(NewErrHandler(func(_ context.Context, err error) error {
		return err
	}))
}

// vetStart resolves the meta for dispatching a handler into wv and checks the wave
// is not yet done. A body may dispatch (Start/Submit) from ANY context, including a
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
	ctx, meta, owned := wv.topLevelCtxMeta(ctx, taskContext, func(contextType) {})
	wv.panicIfDone()
	return ctx, meta, owned
}
