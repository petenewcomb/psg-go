// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/petenewcomb/streampool/internal/permits"
	"github.com/petenewcomb/streampool/internal/trace"
	"github.com/petenewcomb/streampool/internal/walklist"

	"github.com/petenewcomb/streampool/internal/cerr"
	"github.com/petenewcomb/streampool/internal/dll"
	"github.com/petenewcomb/streampool/internal/omnipool"
	"github.com/petenewcomb/streampool/internal/rdvq"
	"github.com/petenewcomb/streampool/internal/timerp"
	"github.com/petenewcomb/streampool/internal/wavestate"
	"github.com/petenewcomb/streampool/internal/workq"
)

// Wave is the unit that admits, drains, and cancels a batch of scatter-gather work
// together. It is a small, copyable handle to a pooled, reference-counted substrate
// ([waveImpl]); construct one with [NewWave]. Bind ops to it with op.In(wave) at top
// level, or dispatch from inside a body (the ambient wave). Done/Close are terminal —
// there is no re-arm; the next batch is a fresh [NewWave]. Copies share the same
// underlying wave. It owns NO context — cancellation rides the caller's ctx by
// ancestry.
type Wave struct {
	// h is a weak (referenceless) capture of the substrate: it captures the impl
	// pointer plus the generation, so a Get after the wave has drained-and-recycled
	// fails cleanly rather than misidentifying a reused incarnation. The owner
	// reference (refs=1) lives on the impl from NewWave until Close, keeping the impl
	// alive across the open-but-idle window.
	h omnipool.WeakRef[*waveImpl]
}

// wavePool is the shared pool of reference-counted wave substrates. Get hands out an
// impl with a single (owner) reference and a warm, one-time-Init'd substrate; Release
// recycles it (running Reset) only when the last reference is dropped.
var wavePool = omnipool.ForRefCounted[waveImpl]()

// NewWave constructs a fresh, open Wave in the scope of ctx, which must be a
// top-level ctx of a scope: the ctx [Run] passes to its function, or
// one derived from it outside any body. It panics on any other ctx, and
// once the scope's [Drain] has started. Close the wave when no more
// top-level work will be added, and [Wave.Drain] it, or leave both to the
// scope's drain.
//
// A wave is only a join: it has no flow or errors of its own. Its work ends without a
// drain once it is closed, but skim values and errors wait for a pump of the scope, and
// any submit, skim or drain at the scope's top level can be the one that gets them.
func NewWave(ctx context.Context) Wave {
	_, rs := scopeTopLevel(ctx, "NewWave")
	return Wave{h: omnipool.NewWeakRef(rs.newWave())}
}

// Close closes the wave and drops the owner reference. The drop happens exactly once —
// only on the goroutine that wins the Open→Closed transition — so the "Close may be
// called more than once" contract holds and the owner reference is never
// double-released.
//
// A closed wave is done as soon as no work and no pin ([Wave.Pin]) is left in it. Until then
// it takes submits as before; after that they return [ErrWaveDone]. So a submit after Close
// is sure to be in time only from the wave's own work, or while something is known to keep
// the wave from being done. A wave that is fed without a pause may never be done.
func (w Wave) Close() {
	impl, ok := w.h.Get()
	if !ok {
		return // already closed and recycled
	}
	defer wavePool.Release(impl)
	if impl.Close() {
		wavePool.Release(impl) // drop the owner reference
	}
}

// Pin keeps the wave from being done until [Wave.Unpin], as if it had one more piece of
// work. It is for work that the wave cannot see, such as a callback from elsewhere, or a
// follow-up that is to submit to it:
//
//	if err := w.Pin(); err != nil {
//		return err
//	}
//	err := WithFlow(ctx, body,
//		FlowFollowUpFn(func(context.Context) error { w.Unpin(); return nil }),
//		FlowFollowUpFn(func(ctx context.Context) error { return done.In(w).Submit(ctx, id) }))
//
// The follow-up that is registered last runs first, and the other one after all that it
// started.
//
// Pin may be called from any goroutine. It returns [ErrWaveDone] if the wave is done, and
// then there is nothing to unpin. Pins count: each needs an Unpin of its own. The drains of
// the wave and of its scope wait for them, also once the scope's context is cancelled, so a
// pin that is never released holds up [Run] forever.
//
// A pin does not hold back flushes: in a closed wave they are due whenever its work runs
// out. A submit to a funnel after that starts another accumulator instance.
func (w Wave) Pin() error {
	wv, ok := w.h.Get()
	if !ok {
		return ErrWaveDone
	}
	if !wv.state.TryIncrementReference() {
		wavePool.Release(wv)
		return ErrWaveDone
	}
	wv.pins.Add(1) // the pin keeps both references
	return nil
}

// Unpin releases one [Wave.Pin]. It panics if there is none.
func (w Wave) Unpin() {
	wv, ok := w.h.Get()
	if ok {
		defer wavePool.Release(wv)
	}
	for ok {
		n := wv.pins.Load()
		if n == 0 {
			break
		}
		if wv.pins.CompareAndSwap(n, n-1) {
			wv.releaseResolved(true)
			return
		}
	}
	panic("streampool: Unpin of a wave without a pin")
}

// Drain closes the wave, then runs handlers of any wave of its scope (see [Run]) until
// this wave is done. ctx must be a top-level ctx of the wave's scope. It
// returns nil once the wave is done, or the next handler error, which can
// be of another wave, or ctx error: call it again to continue. A drain whose ctx ends leaves queued
// work for the next drain.
func (w Wave) Drain(ctx context.Context) error {
	impl, ok := w.h.Get()
	if !ok {
		return nil // already drained and recycled
	}
	defer wavePool.Release(impl)
	if impl.Close() {
		wavePool.Release(impl) // drop the owner reference
	}
	return impl.drain(ctx)
}

// waveImpl is the pooled substrate behind a [Wave]. It owns the batch lifecycle —
// wavestate (Open→Done), the governed work queue — and dispatches op
// bodies onto the global worker pool (defaultPool). It is reference-counted
// (embeds [omnipool.WeakRefCounter] — the generation-guarded counter, because the user's
// Wave and cross-lifetime holders capture it as a weak [omnipool.WeakRef]): framework
// sub-waves draw a warm impl from the pool and it is recycled only when the last reference
// drops, deferring reuse past any straggler. [waveImpl.Init] brings up the warm queues once
// per physical allocation; [waveImpl.Reset] re-opens a recycled impl to a fresh cycle
// without re-Init'ing them. It owns NO context — cancellation rides the caller's ctx.
//
//nolint:contextcheck // background context used only for tracing
type waveImpl struct {
	// WeakRefCounter is the object-lifetime counter (packed generation + refs). It MUST NOT
	// be copied, and Reset MUST NOT touch it — the generation must survive recycling.
	omnipool.WeakRefCounter

	// Links lists the wave in its scope's waves from NewWave to its
	// Done (the default wave is not listed).
	dll.Links[*waveImpl]

	state wavestate.WaveState

	// scope is the wave's scope, which owns the work queue every wave
	// of the scope shares: skim work submitted to the wave lands there and is
	// driven by whoever skims, drains, or helps. A top-level dispatch pumps
	// it empty before adding more (yield). The wave holds a reference on the
	// scope from its creation to its recycle.
	scope *runScope

	// done is where drains wait for the wave's Done.
	done doneSignal

	// funnels has the state of each funnel used in the wave, until the wave's recycle.
	funnels walklist.List[*funnelCore]
	// funnelMu is held to add one.
	funnelMu sync.Mutex
	// flusher is the wave's flush task.
	flusher waveFlusher

	// pins counts the user's pins. Each has a reference on state and one on the impl.
	pins atomic.Int64
}

// boundTask is the internal interface every task work item satisfies.
// Launcher constructs boundTask values and feeds them through
// [Wave.newTaskWork] for execution on a worker.
type boundTask interface {
	Execute(ctx context.Context, completedFn func())
	Free()
}

//nolint:contextcheck // background context for tracing; submitCtx is the body-ctx borrow source
func (wv *waveImpl) newTaskWork(
	submitCtx context.Context, task boundTask, h *heldPermit, reg *Regulator,
) *taskWork {
	traceRegion := "Wave.newTaskWork"

	wk := taskWorkPool.Get()
	wk.Init(wv)
	wk.task = task
	wk.h = h
	if h != nil {
		// Reuse the handle's bound release method value (lazily bound once per pooled
		// handle, preserved across Reset) so a limited dispatch does not allocate a fresh
		// method-value closure here every time.
		if h.releaseFn == nil {
			h.releaseFn = h.release
		}
		wk.completedFn = h.releaseFn
	}
	wk.wave = wv
	// Borrow the body context at dispatch (descended from the submit ctx, so
	// cancellation rides ancestry), resolving the source meta here on the
	// dispatcher's goroutine where it is provably alive. The borrow pins it as
	// parent but stays a permitRoot for synchronous-extent walks; the worker's
	// E is stamped at Execute, not known yet here.
	srcMeta, _ := metaFromContext(submitCtx)
	wk.bodyCtx, wk.bodyMeta = borrowBodyContext(submitCtx, srcMeta, wv, taskContext, h, nil)
	wk.bodyMeta.reg = reg
	if h != nil {
		// The body meta is the admission's account anchor: registrations and
		// parked returns open their per-pool accounts on it, and its release
		// settles whatever stays open.
		h.anchorTo(wk.bodyMeta)
		h.reg = reg
	}

	trace.Logf(context.Background(), traceRegion, "Wave=%p created %v", wv, wk)
	return wk
}

type taskWork struct {
	poolWork
	task boundTask
	// h is the native limiter handle this task's admission runs through; nil for
	// unlimited ops. The taskWork owns the handle's lifecycle: stamped on the body
	// ctxMeta at borrow, the permit acquired at the gate, released at body completion
	// (completedFn) or in Free (idempotent), recycled in Free.
	h           *heldPermit
	completedFn func() // h.release, captured once at creation
	// wave is the dispatching Wave; stored so Free() satisfies workq.Work (no-arg)
	// and stamped onto the body ctxMeta so nil-wave op dispatches from the task body
	// can resolve it.
	wave *waveImpl
	// bodyCtx is the body context borrowed at dispatch (borrowBodyContext),
	// descended from the submit ctx and carrying bodyMeta; the task body runs
	// under it and Free returns it. bodyMeta is the same meta the ctx carries,
	// kept so Execute can stamp the worker's E without a ctx.Value lookup.
	bodyCtx  context.Context //nolint:containedctx // the borrowed body ctx, released in Free
	bodyMeta *ctxMeta
}

func (wk *taskWork) Reset() {
	wk.poolWork = poolWork{}
	wk.task = nil
	wk.h = nil
	wk.completedFn = nil
	wk.wave = nil
	wk.bodyCtx = nil
	wk.bodyMeta = nil
}

// Run is the [execpool.Task] entry: the executor hands it the worker environment ee and
// Run owns ALL of its own cleanup. It runs the body against ee and frees the work. The
// executor never touches a body through the priority controller — Run is the whole
// contract (no Execution, no confirm-execute; admission already happened on the scheduler
// side, and the post-work called ex.Starting before PushBack).
func (wk *taskWork) Run(ee *workerExEnv) {
	defer wk.Free()
	wk.run(ee)
}

// run executes the task body against the per-worker environment ee. The body context
// (bodyCtx) was borrowed at dispatch; run stamps ee — the only piece not known until a
// worker picks the task up — onto the body meta and runs the body under bodyCtx. The held
// limiter request was stamped at borrow. It takes ee directly (not via the worker ctx), so
// it carries no Execution and no ctx dependency — the shape the executor pool's Task.Run
// needs.
func (wk *taskWork) run(ee *workerExEnv) {
	wk.bodyMeta.executionEnvironment = ee
	// The scope's cancel frees every task that has not started (CANCEL FREES
	// ALL QUEUED WORK, PN 2026-10-22): the unit fails via Run's Free.
	if wk.wave.scope.ctx.Err() != nil {
		return
	}
	// The run-boundary claim, on the worker: reserved converts to in-use
	// immediately before the body executes, so in-use ⇒ genuinely executing
	// stays exact. A miss blocks here on the pool's claimant queue — a drain
	// racing the dispatch just delays the start, repaid front-first. A
	// refusal or a body-context cancellation skips the body: the unit fails
	// via the freed-without-executing path (Run's Free).
	if wk.h != nil && !wk.h.claim(wk.bodyCtx) {
		return
	}
	//nolint:contextcheck // the body runs under the borrowed body ctx by design
	wk.task.Execute(wk.bodyCtx, wk.completedFn)
}

//nolint:contextcheck // background context used only for tracing
func (wk *taskWork) Free() {
	traceRegion := "taskWork.Free"
	defer trace.StartRegion(context.Background(), traceRegion).End()
	trace.Logf(context.Background(), traceRegion, "%v", wk)

	wave := wk.wave
	wk.task.Free()
	if wk.h != nil {
		// Normal completion already released (completedFn); release here is the
		// idempotent backstop for tasks freed without executing (dispatch failure,
		// cancellation drain) — a held permit is given back, a never-acquired handle
		// no-ops.
		wk.h.free()
		wk.h = nil
	}
	// Return the body context borrowed at dispatch — its child ctx to ctxpool and
	// its meta to bodyMetaPool. Runs whether or not the body executed (a task freed
	// without running still borrowed at dispatch).
	if wk.bodyCtx != nil {
		releaseBodyContext(wk.bodyCtx)
		wk.bodyCtx = nil
		wk.bodyMeta = nil
	}
	wk.Close(wave)
	taskWorkPool.Release(wk)
}

var taskWorkPool = omnipool.For[taskWork]()

// Init brings up the one-time warm substrate, called once per physical allocation by
// the pool ([omnipool.Initer]). It Inits the nbcq-backed queues — kept warm across
// recycles, NEVER re-Init'd (the twin-anchor design forbids the count restart).
func (wv *waveImpl) Init() {
	wv.done.init(&wv.state)
	wv.flusher.wave = wv
	wv.state.Init(wv)
}

// Reset re-opens a recycled impl to a fresh Open cycle on the last-reference release
// ([omnipool.Resetter]). It clears the per-cycle payload — including its scope
// reference (the scope's last release resets the queue, which forwards any wake
// still held, discards stale registration hints, and asserts it drained) — and
// re-opens wavestate (stage→Open, counters already drained to zero)
// WITHOUT touching the embedded RefCount (whose generation must survive). It runs
// single-owner — a recycle means refs hit zero — so the list clear, the scope
// release, and the state re-open are quiescent (no live holder, no concurrent skim).
func (wv *waveImpl) Reset() {
	if n := wv.pins.Load(); n != 0 {
		panic(fmt.Sprintf("streampool: wave recycled with %d pins", n))
	}
	for q := wv.funnels.Front(); q != nil; q = wv.funnels.Front() {
		wv.funnels.RemoveFront()
		q.impl.recycle()
	}
	wv.flusher.sweep.Store(false)
	wv.done.waiters.Reset()
	runScopePool.Release(wv.scope)
	wv.scope = nil
	wv.state.Init(wv)
}

// OnDone implements [wavestate.Owner]: its scope unlists it and drops
// its reference on the default wave, and its drains end.
func (wv *waveImpl) OnDone() {
	wv.scope.waveDone(wv)
	wv.done.notifyAll()
}

// doneSignal is the [blockPoint] of a wave's drains: its Done.
type doneSignal struct {
	state   *wavestate.WaveState
	waiters rdvq.Waiters[permits.Wake]
}

func (d *doneSignal) init(state *wavestate.WaveState) {
	d.state = state
	d.waiters.Init()
}

// shouldWait implements blockPoint.
func (d *doneSignal) shouldWait() bool { return !d.state.IsDone() }

// WaitFunc implements blockPoint.
func (d *doneSignal) WaitFunc(
	confirmFn func() bool, selectFn rdvq.WaitSelectFunc[permits.Wake],
) (permits.Wake, bool) {
	return d.waiters.WaitFunc(confirmFn, selectFn)
}

// notifyAll ends every wait. The state is Done first, so a drain that registers
// after the last notification does not wait.
func (d *doneSignal) notifyAll() {
	for d.waiters.Notify(permits.Wake{}) {
	}
}

// OnFlushing implements [wavestate.Owner]: the wave has closed and its work has ended.
// The flush task then takes every instance. The transition runs on whatever goroutine
// ended the last work, so no user code may run here.
func (wv *waveImpl) OnFlushing() {
	if wv.funnels.Front() == nil {
		return
	}
	wv.flusher.sweep.Store(true)
	wv.flusher.start()
}

// skimSessionPool recycles the sessions the drains and helpers open on the
// scope's queue: a session handed to the queue's drive escapes, so a frame
// local would cost an allocation per skim.
var skimSessionPool = omnipool.For[workq.Session[hint]]()

// trySkim runs one available handler, if any. A try pump is in no session.
func (wv *waveImpl) trySkim(ctx context.Context) (bool, error) {
	return wv.scope.workQueue.TryExecuteOne(ctx, nil)
}

// This function is designed to be called before scattering a new task to
// preemptively skim or skim results from completed tasks. This smooths
// execution and adds backpressure that enables operation with unlimited task
// pools. It does not wait, so it lends nothing; bracket is the park bracket of
// the dispatch, which an earlier wait may have left parked.
func (wv *waveImpl) yield(ctx context.Context, deadline time.Time, bracket *lazyPark) error {
	traceRegion := "Wave.yield"
	defer trace.StartRegion(ctx, traceRegion).End()

	ctx, meta, owned := wv.skimCtxMeta(ctx)
	if owned {
		defer releaseTopLevelContext(ctx)
	}
	meta.bracket = bracket
	for {
		ok, err := wv.trySkim(ctx)
		if err != nil {
			return err
		}
		// Test for deadline passing only after trying at least one skim
		if !ok || expired(deadline) {
			break
		}
	}
	return nil
}

const errBlockWaitSignaled = cerr.Error("block wait signaled")

// blockPoint is what a block-and-help waits for.
type blockPoint interface {
	// WaitFunc is the point's one-park protocol — [rdvq.Waiters.WaitFunc]
	// for a waiter set, [rdvq.Waiter.WaitFunc] for a caller-owned waiter: it
	// registers, confirms, and selects in one call, so the pump can place
	// the registration exactly where the block is and nowhere else.
	WaitFunc(confirmFn func() bool, selectFn rdvq.WaitSelectFunc[permits.Wake]) (permits.Wake, bool)

	// shouldWait is the point's part of the confirm: whether the caller
	// should still wait. It runs under the registration.
	shouldWait() bool
}

// blockAndHelp parks at the caller's block point while help-executing this
// wave's work, in the caller's session s on the wave's queue. The pump
// places the registration at point immediately before its
// select and finishes it immediately after: between selects, while a helped
// work item runs, no wait is in flight, so a delivery then finds the caller
// deaf — the truth, since this goroutine is not engaged to take it. A
// confirm that declines short-circuits the park and returns here with
// blockWoken false; a received wake returns as blockWake, the caller's to
// settle (used-or-forwarded, [rdvq.Notification]). bracket is the caller's park
// bracket: it parks at each select, and a handler takes the units back. The
// park is correctness-required, not just utilization: without it, a
// subwave-top-level dispatch acquiring a limiter held by this same goroutine's
// enclosing body self-deadlocks (see "Where suspend fires" in
// docs/limiter-suspend-resume.md).
func (wv *waveImpl) blockAndHelp(
	ctx context.Context,
	s *workq.Session[hint],
	blockDeadline time.Time,
	point blockPoint,
	bracket *lazyPark,
) (blockWoken bool, blockWake permits.Wake, err error) {
	traceRegion := "Wave.blockAndHelp"
	defer trace.StartRegion(ctx, traceRegion).End()
	trace.Logf(ctx, traceRegion, "Wave=%p", wv)
	ctx, meta, owned := wv.skimCtxMeta(ctx)
	if owned {
		defer releaseTopLevelContext(ctx)
	}
	adder := blockingWorkAdderPool.Get()
	defer blockingWorkAdderPool.Release(adder)
	adder.wave = wv
	adder.meta = meta
	adder.blockDeadline = blockDeadline
	adder.point = point
	adder.bracket = bracket
	meta.bracket = bracket

	err = s.ExecuteOne(ctx, adder.addWorkFn, nil)
	wv.scope.pumpLeft(err) //nolint:contextcheck // freeing runs no user code
	if errors.Is(err, errBlockWaitSignaled) {
		err = nil
	}
	return adder.blockWoken, adder.blockWake, err
}

var blockingWorkAdderPool = omnipool.For[blockingWorkAdder]()

// blockingWorkAdder carries a block point through the wave's drive: its
// addWork is the park of block-and-help, the wave's park with the block
// point's registration nested inside.
type blockingWorkAdder struct {
	wave          *waveImpl
	meta          *ctxMeta
	blockDeadline time.Time
	point         blockPoint
	bracket       *lazyPark
	blockWoken    bool
	blockWake     permits.Wake

	// parkCtx and workWaitCh are the inputs of the park that runs now, and
	// workWoken, workWake and err its results, for confirm and selectWake.
	parkCtx    context.Context //nolint:containedctx // set only while addWork runs
	workWaitCh <-chan hint
	workWoken  bool
	workWake   hint
	err        error

	addWorkFn    workq.AddWorkFunc[hint]
	confirmFn    func() bool
	selectWakeFn rdvq.WaitSelectFunc[permits.Wake]
}

func (a *blockingWorkAdder) Init() {
	a.addWorkFn = a.addWork
	a.confirmFn = a.confirm
	a.selectWakeFn = a.selectWake
}

func (a *blockingWorkAdder) Reset() {
	*a = blockingWorkAdder{
		addWorkFn:    a.addWorkFn,
		confirmFn:    a.confirmFn,
		selectWakeFn: a.selectWakeFn,
	}
}

// addWork is the block-and-help park. The block registration lives here,
// immediately before the select, and closes immediately after — register,
// confirm (a decline surfaces as errBlockWaitSignaled), select — so a
// delivery between selects finds the caller deaf, which is the truth while
// a helped item runs.
func (a *blockingWorkAdder) addWork(
	ctx context.Context,
	workWaitCh <-chan hint,
) (r workq.AddWorkResult[hint]) {
	// The release can grant what the caller waits for at once; the confirm sees
	// it.
	a.bracket.Secure()
	a.parkCtx, a.workWaitCh = ctx, workWaitCh
	blockWake, blockWoken := a.point.WaitFunc(a.confirmFn, a.selectWakeFn)
	workWoken, workWake, err := a.workWoken, a.workWake, a.err
	a.parkCtx, a.workWaitCh = nil, nil
	a.workWoken, a.workWake, a.err = false, hint{}, nil
	if blockWoken {
		// A block wake ends the pump, whether the select took it or it
		// reached the waiter late, as the park withdrew.
		a.blockWoken = true
		if blockWake.Conserved() {
			a.blockWake = blockWake
		}
		if err == nil {
			err = errBlockWaitSignaled
		}
	}
	if workWoken {
		r.Notified(workWake)
	}
	if err != nil {
		r.Failed(err)
	}
	return r
}

// confirm is the park's confirm: a block point that no longer waits ends the
// pump.
func (a *blockingWorkAdder) confirm() bool {
	if a.point.shouldWait() {
		return true
	}
	a.err = errBlockWaitSignaled
	return false
}

// selectWake is the park's select: the block point's wake beside the wave's
// own.
func (a *blockingWorkAdder) selectWake(blockWaitCh <-chan permits.Wake) (permits.Wake, bool) {
	// If the timer fires, this returns up through errBlockWaitSignaled.
	blockTimer := deadlineTimer(a.blockDeadline)
	defer timerp.Put(blockTimer)
	var blockWoken bool
	var blockWake permits.Wake
	a.workWoken, a.workWake, blockWoken, blockWake, a.err = a.wave.skimSelectBlocking(
		a.parkCtx, waitDone(a.parkCtx), a.workWaitCh, timerCh(blockTimer), blockWaitCh)
	return blockWake, blockWoken
}

//nolint:gocritic // one result per select outcome: two channels carry a conserved wake alongside their signal
func (wv *waveImpl) skimSelectBlocking(
	ctx context.Context,
	done <-chan struct{},
	workWaitCh <-chan hint,
	blockTimerCh <-chan time.Time,
	blockWaitCh <-chan permits.Wake,
) (
	workWoken bool, workWake hint,
	blockWoken bool, blockWake permits.Wake,
	err error,
) {
	traceRegion := "Wave.skimSelect"
	trace.Logf(ctx, traceRegion,
		"entering select: workWaitCh=%p, blockWaitCh=%p", workWaitCh, blockWaitCh)
	select {
	case n := <-workWaitCh:
		trace.Logf(ctx, traceRegion, "received wake from workWaitCh=%p", workWaitCh)
		workWoken, workWake = true, n
	case <-blockTimerCh:
		trace.Logf(ctx, traceRegion, "received block deadline timer signal")
		err = errBlockWaitSignaled
	case n := <-blockWaitCh:
		trace.Logf(ctx, traceRegion, "received wake from blockWaitCh=%p", blockWaitCh)
		blockWoken, blockWake = true, n
		err = errBlockWaitSignaled
	case <-done:
		trace.Logf(ctx, traceRegion, "received context done signal")
		err = ctx.Err()
	}
	return workWoken, workWake, blockWoken, blockWake, err
}

// skimPostWork is the admission step of a top-level skim submit: it puts the
// skim work on the wave's queue. The push never refuses, so the post always starts; it is a Work only because a
// top-level dispatch runs through the inline driver at the ctxMeta seam. A
// nested skim submit accepts directly (Skimmer.submit).
type skimPostWork struct {
	poolWork
	wave *waveImpl
	work boundSkimWork
}

func (wk *skimPostWork) Init(wv *waveImpl, work boundSkimWork) {
	wk.poolWork.Init(wv)
	wk.wave = wv
	wk.work = work
}

//nolint:contextcheck // background context used only for tracing
func (wk *skimPostWork) Execute(ctx context.Context, ex workq.Execution) error {
	traceRegion := "skimPostWork.Execute"
	defer trace.StartRegion(ctx, traceRegion).End()
	trace.Logf(ctx, traceRegion, "%v", wk)
	wk.wave.acceptSkim(wk.work)
	wk.work = nil // owned by the queue now
	ex.Starting()
	return nil
}

//nolint:contextcheck // background context used only for tracing
func (wk *skimPostWork) Free() {
	traceRegion := "skimPostWork.Free"
	defer trace.StartRegion(context.Background(), traceRegion).End()
	trace.Logf(context.Background(), traceRegion, "%v", wk)

	// Free the nested work item if we still own it
	if wk.work != nil {
		trace.Logf(context.Background(), traceRegion, "wk.work.Free()")
		wk.work.Free()
		wk.work = nil
	}

	wk.Close(wk.wave)
	skimPostWorkPool.Release(wk)
}

var skimPostWorkPool = omnipool.For[skimPostWork]()

//nolint:contextcheck // background context used only for tracing
func (wv *waveImpl) newSkimPostWork(skimWork boundSkimWork) *skimPostWork {
	traceRegion := "Wave.newSkimPostWork"

	wk := skimPostWorkPool.Get()
	wk.Init(wv, skimWork)

	trace.Logf(context.Background(), traceRegion, "Wave=%p created %v", wv, wk)
	return wk
}

// trySkimOne runs one handler of the scope that is ready, if any, without
// waiting (the package-level [TrySkim]); wv is the wave the drive meta binds
// to.
func (wv *waveImpl) trySkimOne(ctx context.Context) (bool, error) {
	traceRegion := "Wave.trySkimOne"
	defer trace.StartRegion(ctx, traceRegion).End()

	ctx, _, owned := wv.skimCtxMeta(ctx)
	if owned {
		defer releaseTopLevelContext(ctx)
	}
	return wv.trySkim(ctx)
}

// drain runs handlers of any wave of the scope until wv is done (Wave.Drain
// after its close, and the scope's Drain on the default wave). ctx must be a
// top-level ctx of wv's scope (check 1).
func (wv *waveImpl) drain(ctx context.Context) error {
	traceRegion := "Wave.drain"
	defer trace.StartRegion(ctx, traceRegion).End()
	wv.vetPump(ctx, "Drain")

	// A wave already done needs no drive.
	if wv.state.IsDone() {
		return nil
	}

	// One park bracket for the drain: a body driving it, e.g. of its own scope
	// inside Run, lends its units at each wait and has them while a
	// handler runs.
	ctx, meta, owned := wv.skimCtxMeta(ctx)
	if owned {
		defer releaseTopLevelContext(ctx)
	}
	lp := newLazyPark(meta)
	defer lp.end(ctx)
	meta.bracket = lp

	s := skimSessionPool.Get()
	defer skimSessionPool.Release(s)
	s.Begin(&wv.scope.workQueue)
	defer s.End()
	adder := blockingWorkAdderPool.Get()
	defer blockingWorkAdderPool.Release(adder)
	adder.wave, adder.meta, adder.point = wv, meta, &wv.done
	adder.bracket = lp
	adder.blockDeadline = Forever
	for !wv.state.IsDone() {
		if err := s.ExecuteOne(ctx, adder.addWorkFn, nil); err != nil && !errors.Is(err, errBlockWaitSignaled) {
			wv.scope.pumpLeft(err) //nolint:contextcheck // freeing runs no user code
			return err
		}
	}
	return nil
}

// trySkimAll runs every handler of the scope that is ready, without waiting
// for more (the package-level [TrySkimAll]).
func (wv *waveImpl) trySkimAll(ctx context.Context) error {
	traceRegion := "Wave.trySkimAll"
	defer trace.StartRegion(ctx, traceRegion).End()

	ctx, _, owned := wv.skimCtxMeta(ctx)
	if owned {
		defer releaseTopLevelContext(ctx)
	}
	for {
		if ok, err := wv.trySkim(ctx); err != nil || !ok {
			return err
		}
	}
}

// vetPump is check 1 for a pump of wv's scope: ctx must be a top-level ctx of
// that scope.
func (wv *waveImpl) vetPump(ctx context.Context, what string) {
	if _, rs := scopeTopLevel(ctx, what); rs != wv.scope {
		panic("streampool: " + what + " of a wave from the ctx of another scope")
	}
}

type taskPostWork struct {
	poolWork
	wave *waveImpl
	task *taskWork
}

func (wk *taskPostWork) Execute(ctx context.Context, ex workq.Execution) error {
	traceRegion := "taskPostWork.Execute"
	defer trace.StartRegion(ctx, traceRegion).End()
	if trace.IsEnabled() {
		trace.Logf(ctx, traceRegion, "%v", wk)
	}

	// Hand the admitted body to the EXECUTOR (dispatch/execution split): the body runs
	// off the scheduler so it never pins one. Only the inline top-level dispatch may
	// block (ex.MayBlock): it blocks as demand until an executor takes the body. That
	// blocking PushBack runs only on a top-level producer goroutine — never on an
	// executor body goroutine (nested submits are dropped to the scheduler, not run
	// inline) — so it can never wedge waiting for an executor. Every other driver (a
	// controller's pass, a one-shot try) hands the body to the executor's backlog, so an
	// admitted body always starts.
	if !ex.MayBlock() {
		bodyExecutor.Accept(wk.task)
		ex.Starting()
		wk.task = nil // ownership transferred to the executor, which runs + Frees it
		return nil
	}
	err := bodyExecutor.PushBack(waitCanceler(ctx), wk.task)
	if err == nil {
		ex.Starting()
		wk.task = nil
	}
	return err
}

//nolint:contextcheck // background context used only for tracing
func (wk *taskPostWork) Free() {
	traceRegion := "taskPostWork.Free"
	defer trace.StartRegion(context.Background(), traceRegion).End()
	trace.Logf(context.Background(), traceRegion, "%v", wk)

	// Free the nested task work if we still own it
	if wk.task != nil {
		trace.Logf(context.Background(), traceRegion, "wk.task.Free()")
		wk.task.Free()
	}

	wk.Close(wk.wave)
	taskPostWorkPool.Release(wk)
}

var taskPostWorkPool = omnipool.For[taskPostWork]()

type poolWork struct {
	workq.WorkItem
	open bool // between Init and Close
}

func (wk *poolWork) Init(wv *waveImpl) {
	wk.WorkItem.Init()
	wk.open = true
	trace.Logf(context.Background(), "poolWork.Init", "%v", &wk.WorkItem)
	wv.state.IncrementWork()
	// Per-holder object-lifetime reference, parallel to the wavestate work reference:
	// this work item keeps the impl alive for as long as it holds its naked *waveImpl.
	// Minted under the dispatching method's live Get (refs >= 1), so it cannot race a
	// recycle or increment from zero. Released in Close, beside DecrementWork.
	wv.AddRef()
}

//nolint:contextcheck // background context used only for tracing
func (wk *poolWork) Close(wv *waveImpl) {
	if !wk.open {
		// This check and panic is best-effort only as it may also be a race if
		// Close() is called from multiple goroutines -- which it should not be.
		panic("already closed")
	}
	wk.open = false
	trace.Logf(context.Background(), "poolWork.Close", "%v", &wk.WorkItem)
	wv.state.DecrementWork()
	// Drop the per-holder object-lifetime reference (paired with Init's AddRef), AFTER
	// DecrementWork has run any Done transition: on the last reference this recycles the
	// impl (running Reset), which is safe precisely because refs hit zero means this is
	// the sole remaining holder.
	wavePool.Release(wv)
}

func (wv *waveImpl) newTaskPostWork(task *taskWork) workq.Work {
	wk := taskPostWorkPool.Get()
	wk.Init(wv)
	wk.wave = wv
	wk.task = task
	return wk
}

// acceptSkim puts a skim value on the scope's queue, counted as unskimmed
// first, so no pump sees an uncounted value.
func (wv *waveImpl) acceptSkim(work boundSkimWork) {
	work.countSkim()
	rs := wv.scope // lives as long as the caller's reference on wv
	rs.workQueue.Accept(work)
	if rs.terminated.Load() {
		rs.freeQueued() // nobody else pumps the scope any more
	}
}

// vetScope returns an ErrTerminated for a dispatch into a terminated scope, from
// a body that was running when the scope ended.
func (wv *waveImpl) vetScope() error {
	if wv.scope.terminated.Load() {
		return errScopeTerminated
	}
	return nil
}

// Close changes the wave's state from open to closed, which allows it to eventually
// progress to the done state once all its work completes and its pins are released.
//
// Close may be called from any goroutine and may safely be called more than once.
//
// Close transitions the substrate Open→Closed and reports whether THIS call won the
// transition (the winning caller is the one that drops the owner reference; see
// [Wave.Close]). Safe to call from any goroutine and more than once — only the winner
// returns true.
//
//nolint:contextcheck // background context used only for tracing
func (wv *waveImpl) Close() bool {
	traceRegion := "Wave.Close"
	defer trace.StartRegion(context.Background(), traceRegion).End()

	return wv.state.Close()
}

// resolveWave returns the wave that a submit goes to: the op's bound wave, or else the
// ambient one of ctx, which the framework stamps onto a body's. ok is false if that wave is
// done; the caller surfaces that as [ErrWaveDone]. It panics if there is no wave. In a
// follow-up, see resolveFromFollowUp.
//
// The caller has a reference on the result, and must drop it with releaseResolved(pinned)
// once it has dispatched: that keeps the impl alive while the meta and the work item are
// made. pinned says that it has one on the wave's state too. With that the wave is not done
// before the submit has added to it, so a submit that races with the wave's end is either in
// time or refused. Work of the wave itself needs none.
func resolveWave(opWave Wave, ctx context.Context) (wv *waveImpl, pinned, ok bool) {
	meta, _ := metaFromContext(ctx)
	if meta != nil && meta.followUp {
		return meta.resolveFromFollowUp(opWave)
	}
	switch {
	case !opWave.h.Empty():
		if wv, ok = opWave.h.Get(); !ok {
			return nil, false, false
		}
	case meta == nil || meta.wave == nil:
		panic("op constructed with nil wave dispatched without op.In(wave) and outside any wave body")
	default:
		// Live: the running body that stamped it, or Run, has a reference on it.
		wv = meta.wave
		wv.AddRef()
	}
	return wv.pinFor(meta)
}

// pinFor finishes resolveWave for a submit from meta, which can be nil. It takes over the
// caller's reference on wv.
func (wv *waveImpl) pinFor(meta *ctxMeta) (_ *waveImpl, pinned, ok bool) {
	if meta != nil && meta.wave == wv && !meta.IsTopLevel() {
		return wv, false, true
	}
	if !wv.state.TryIncrementReference() {
		wavePool.Release(wv)
		return nil, false, false
	}
	return wv, true, true
}

// resolveFromFollowUp is resolveWave in a follow-up, which belongs to the scope where it was
// registered (docs/plan/follow-ups.md). Without a bound wave its submits go to the default
// wave of that scope. ok is also false if that scope has ended, or if the flow ended outside
// it and the wave is one of that scope.
func (cm *ctxMeta) resolveFromFollowUp(opWave Wave) (wv *waveImpl, pinned, ok bool) {
	if cm.home.h.Empty() {
		panic("streampool: a submit from a follow-up that was registered outside any scope; " +
			"register it with the scope's context")
	}
	if opWave.h.Empty() {
		opWave = cm.home
	}
	if cm.wave == nil {
		return nil, false, false // it runs in place, since its scope has ended
	}
	if wv, ok = opWave.h.Get(); !ok {
		return nil, false, false
	}
	if !cm.reaches(wv.scope) {
		home, running := cm.home.h.Get()
		left := !running || home.state.IsDone() || home.scope == wv.scope
		if running {
			wavePool.Release(home)
		}
		if left {
			wavePool.Release(wv)
			return nil, false, false
		}
		// vetScopeReach refuses it.
	}
	return wv.pinFor(cm)
}

// releaseResolved drops what resolveWave took.
func (wv *waveImpl) releaseResolved(pinned bool) {
	if pinned {
		wv.state.DecrementReference()
	}
	wavePool.Release(wv)
}

// defaultWaveOf is for the InDefaultWave methods.
func defaultWaveOf(ctx context.Context) Wave {
	var w Wave
	if meta, _ := metaFromContext(ctx); meta != nil {
		meta.vetNotExpiredPin()
		w = meta.defaultWave()
	}
	if w.h.Empty() {
		panic("streampool: InDefaultWave needs the context of a scope")
	}
	return w
}
