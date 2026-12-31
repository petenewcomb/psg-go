// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/petenewcomb/streampool/internal/dll"
	"github.com/petenewcomb/streampool/internal/omnipool"
	"github.com/petenewcomb/streampool/internal/permits"
	"github.com/petenewcomb/streampool/internal/rdvq"
	"github.com/petenewcomb/streampool/internal/workq"
)

// WithPool runs fn in a new pool scope and returns when every wave of the
// pool is done. The ctx fn receives is the pool's top-level ctx: it creates
// waves ([NewWave]), dispatches into them, and pumps the pool ([TrySkim],
// [TrySkimAll], [Drain], [Wave.Drain]). A dispatch from it with no op.In
// goes to the pool's default wave. Every goroutine that uses the pool's ctx
// must be done with it before fn returns. The pool's ctx is cancelled when ctx is,
// and when WithPool returns.
//
// Several goroutines may use the pool's ctx at the same time. Each then runs
// skim handlers in its submits, skims and drains, so handlers can run at the
// same time, and results that were submitted one after another can be handled
// out of order. With one goroutine at a time, neither happens.
//
// After fn returns, WithPool drains the pool: it closes every wave and runs
// handlers until all of them are done. It returns fn's error and every
// handler error that no drain inside fn returned, joined. If the pool's ctx
// is cancelled, work that has not started is freed without running, and
// WithPool returns the cancellation's cause joined with the other errors.
//
// If fn, or a handler that WithPool runs, panics or calls [runtime.Goexit],
// WithPool does not wait: it cancels the pool's ctx with the cause
// [ErrTerminated], frees the work that has not started, and lets the panic
// or Goexit go on. Bodies that are running keep running until they return, and
// what they submit is refused with that error. As at a cancellation, a funnel
// still flushes the values that it holds.
//
// A body or skim handler that needs to drive work of its own calls WithPool
// with its ctx: the inner pool is independent of the outer one, which waits
// for it.
//
// WithPool nests, like any call, and all work in it has ended when it returns. So the
// pool is where the context of work belongs: its cancellation, the flow around it
// ([WithFlow]), which also a funnel's flush sees, and its errors. If errors must reach
// the code that has a piece of work, give that work a pool of its own: the waves of one
// pool share their errors. Use waves in one pool where joins have to overlap.
func WithPool(ctx context.Context, fn func(ctx context.Context) error) error {
	ps := poolScopePool.Get()
	poolCtx, meta := ps.open(ctx)
	drained := false
	//nolint:contextcheck // frees queued work unrun, whatever ctx fn had
	defer func() {
		if !drained {
			ps.terminate()
		}
	}()

	var errs []error
	if err := fn(poolCtx); err != nil {
		errs = append(errs, err)
	}
	errs = ps.finalDrain(poolCtx, errs)
	drained = true
	// FINAL DRAIN ERRORS (PN 2026-10-22): once the pool's ctx has ended,
	// every error that is its cause or its Err is dropped, and the cause
	// leads the rest.
	ended, cause := endOf(poolCtx)
	ps.close(meta)
	if ended != nil {
		kept := errs[:0]
		for _, e := range errs {
			if !errors.Is(e, cause) && !errors.Is(e, ended) {
				kept = append(kept, e)
			}
		}
		errs = append([]error{cause}, kept...)
	}
	return errors.Join(errs...)
}

// endOf returns ctx's Err and Cause, both nil if it is not cancelled. The
// lookup of a cause makes ctx's own cancel context.
func endOf(ctx context.Context) (ended, cause error) {
	if ended = ctx.Err(); ended != nil {
		cause = context.Cause(ctx)
	}
	return ended, cause
}

// poolScope is a pool scope's internal object (WORKING_NOTES (B) DELTA 1,
// PN 2026-10-18): it owns the pool's work queue, which every wave of the
// pool shares, the pool's default wave, and the list of its other waves. It
// is pooled and reference-counted: WithPool holds a reference for its call,
// and each wave from its creation to its recycle, so the queue outlives
// every item that can reach it (items count against their wave, and an
// item resting at a permit pool attends through the queue's relay). Init
// brings the queue up once per allocation (it is never re-Inited); Reset
// asserts it drained.
type poolScope struct {
	omnipool.StrongRefCounter

	// workQueue is the pool's pump: skim work submitted to any wave of the
	// pool lands here and is driven by whoever skims, drains, or helps.
	workQueue workq.Accepted[hint]

	// ctx is the ctx that fn receives, from open to close. It is cancelled when
	// WithPool's ctx is, and at close. Every start checks it.
	ctx context.Context //nolint:containedctx // the pool's cancellation, read by every start

	// terminated is set when a panic or Goexit ends the pool.
	terminated atomic.Bool

	// meta is the scope meta, the pool's top-level ctx's, from open to
	// close; its parent is the outer extent's meta (nil for a pool opened
	// outside any framework ctx), through which check 2 finds the pool's
	// ancestors.
	meta *ctxMeta

	// defaultWave is the wave a dispatch from the pool's ctx without op.In
	// goes to. Each other wave holds a reference on it until its own Done,
	// so the default wave is Done only when every wave of the pool is
	// (POOL DRAIN = DRAIN OF THE DEFAULT WAVE, PN 2026-10-22).
	defaultWave *waveImpl

	// flow is the rider chain of the pool's ctx, while WithPool runs. The extent that
	// WithPool is called in covers it. It is set and cleared under mu.
	flow atomic.Pointer[flowRiderNode]

	// itemMark marks the values in flow that belong to the item of the accumulate that
	// the pool was opened in. Zero if it was opened elsewhere.
	itemMark uint64

	// unskimmed counts the pool's skim values that wait for their handler to
	// start: from just before the accept onto the queue until a pump takes
	// the value (its handler starts) or it is freed unrun (UNSKIMMED, PN
	// 2026-10-18). It is the pool's skim grounding: saturated above one (one ready while the pump works, a
	// second is backlog), the first hop of every skim submit, and learned by
	// a domain whose body waits on it; only the pool's own parties wait on
	// it (pool-local, PN 2026-12-06).
	unskimmed backlog

	// mu guards waves and draining. waves lists the pool's waves other
	// than the default one, from NewWave to their Done, so the pool's Drain
	// can close them all. draining is set when the pool's Drain starts;
	// NewWave panics after.
	mu       sync.Mutex
	waves    dll.List[*waveImpl]
	draining bool

	// limiters are the permit pools where an item of the pool registered a
	// demand with its attendant armed: where its cancel sweep looks for
	// resting items (CANCEL SWEEP AT WITHPOOL'S END, PN 2026-10-22).
	// Guarded by mu.
	limiters map[*permits.Pool]struct{}

	// rests lists the pool's submits resting at Regulator gates, where its
	// cancel sweep withdraws them. Guarded by mu.
	rests dll.List[*gateRestWork]
}

var poolScopePool = omnipool.ForRefCounted[poolScope]()

// Init brings up the warm queue once per physical allocation
// ([omnipool.Initer]).
func (ps *poolScope) Init() {
	ps.workQueue.Init(nil, func(w workq.Work) hint { return hint{work: w} })
	ps.unskimmed.init(ps)
}

// Reset recycles the scope at its last reference ([omnipool.Resetter]); the
// queue's Reset asserts that it drained. It must not touch the embedded
// counter.
func (ps *poolScope) Reset() {
	ps.workQueue.Reset()
	if n := ps.unskimmed.count.Load(); n != 0 {
		panic(fmt.Sprintf("streampool: pool scope recycled with %d values unskimmed", n))
	}
	ps.unskimmed.resetWaiters()
	if ps.unskimmed.turn.Load() {
		panic("streampool: pool scope recycled while a party has the turn at its skim backlog")
	}
	if ps.waves.Front() != nil {
		panic("streampool: pool scope recycled with waves listed")
	}
	if ps.rests.Front() != nil {
		panic("streampool: pool scope recycled with submits resting at a gate")
	}
	if ps.meta != nil {
		unrefMeta(ps.meta) // a terminated pool's, kept for its running bodies
	}
	ps.ctx, ps.meta = nil, nil
	ps.terminated.Store(false)
	ps.defaultWave = nil
	ps.draining = false
	clear(ps.limiters)
	ps.itemMark = 0
}

// open creates the default wave and the scope meta, and returns the pool's
// ctx. The scope meta (WITHPOOL'S SCOPE META, PN 2026-10-22) starts a new top
// level: its parent is the source meta (ref-pinned, not a permit root, so a
// park inside a body still finds the body's permits), its wave the default
// wave, and it carries the source's flow riders verbatim with no refs (the
// source's extent covers the whole call).
func (ps *poolScope) open(src context.Context) (context.Context, *ctxMeta) {
	// The default wave's owner reference goes at its Close (the pool's
	// Drain); WithPool's own reference keeps it for the call, since the
	// scope meta's wave pointer holds none.
	dw := wavePool.Get()
	dw.AddRef()
	ps.AddRef()
	dw.scope = ps
	ps.defaultWave = dw

	srcMeta, _ := metaFromContext(src)
	if srcMeta != nil {
		srcMeta.vetNotExpiredPin()
	}
	meta := newSealedCtxMeta()
	meta.wave = dw
	meta.ctxType = topLevelContext
	meta.parent = srcMeta
	refMeta(srcMeta)
	exEnv := topLevelExEnvPool.Get()
	meta.executionEnvironment = exEnv
	meta.ownsExEnv = true
	if srcMeta != nil {
		if srcMeta.split {
			// In an accumulate. The pool ends before that returns, so the values of the item
			// are true for all work in it. A submit from it to a pool around it goes without
			// them, as one made in the accumulate itself.
			ps.itemMark = itemMarks.Add(1)
			nodeRef(srcMeta.riders)
			meta.ownRiders(markedValues(srcMeta.reads, ps.itemMark, srcMeta.riders))
		} else {
			meta.inheritFlow(srcMeta)
		}
	}
	ctx := metaCtxPool.WithExtent(src, meta)
	meta.selfCtx = ctx
	ps.ctx = ctx
	ps.meta = meta
	ps.flow.Store(meta.riders)
	return ctx, meta
}

// takeFlow returns the rider chain of the pool's ctx, with a reference on it and one on
// each follow-up in it. It is empty once a panic or a Goexit has unwound WithPool: the
// chain may be gone, and work of the pool can still run.
func (ps *poolScope) takeFlow() *flowRiderNode {
	if ps.flow.Load() == nil {
		return nil
	}
	ps.mu.Lock()
	defer ps.mu.Unlock()
	riders := ps.flow.Load()
	nodeRef(riders)
	flowRefRiders(riders)
	return riders
}

// endFlow is called before WithPool returns or unwinds.
func (ps *poolScope) endFlow() {
	ps.mu.Lock()
	ps.flow.Store(nil)
	ps.mu.Unlock()
}

// close ends the scope's extent after the final drain: the scope meta and
// WithPool's references on the default wave and the scope go. The default
// wave's owner reference went at its Close, in the pool's Drain.
func (ps *poolScope) close(meta *ctxMeta) {
	ps.endFlow()
	ps.meta = nil // ctx stays: a submit after its extent can still count work here
	unrefMeta(meta)
	wavePool.Release(ps.defaultWave)
	poolScopePool.Release(ps)
}

// terminate ends the pool of a WithPool that a panic or a Goexit unwinds, without
// waiting for its running bodies. They hold references on their waves, so the last
// one recycles the scope.
func (ps *poolScope) terminate() {
	metaCtxPool.Cancel(ps.ctx, errPoolTerminated) // before terminated: who sees that frees the queue
	ps.terminated.Store(true)
	ps.endFlow()
	ps.meta.cancelNode.Cancel()
	ps.closeAll()
	ps.sweep()
	ps.freeQueued()
	wavePool.Release(ps.defaultWave)
	poolScopePool.Release(ps)
}

// freeQueued runs the queue of a terminated pool until it is empty: the start
// checks free every item unrun.
func (ps *poolScope) freeQueued() {
	for {
		if ok, err := ps.workQueue.TryExecuteOne(context.Background(), nil); !ok && err == nil {
			return
		}
	}
}

// pumpLeft follows a pump's park that ended in err. The pump can have put back
// a value it was given; once the pool is terminated nobody else would free it.
func (ps *poolScope) pumpLeft(err error) {
	if err != nil && ps.terminated.Load() {
		ps.freeQueued()
	}
}

// newWave creates a wave of the pool: listed, holding a reference on the
// scope and, until its own Done, two on the default wave: one on its state, and
// one on the object, so it is not recycled while this wave's Done ends it.
func (ps *poolScope) newWave() *waveImpl {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if ps.draining {
		panic("streampool: NewWave after the pool's Drain started")
	}
	wv := wavePool.Get()
	ps.AddRef()
	wv.scope = ps
	// The default wave is Open here (draining is false), so an increment
	// from zero is safe; a failure means a NewWave raced the pool's end.
	if !ps.defaultWave.state.TryIncrementReference() {
		panic("streampool: NewWave after the pool's default wave is done")
	}
	ps.defaultWave.AddRef()
	ps.waves.PushBack(wv)
	return wv
}

// waveDone is the scope's part of a wave's OnDone: it leaves the list and drops its references
// on the default wave. It runs once, in the wave's Done transition, while
// the transition's holder still holds the wave.
func (ps *poolScope) waveDone(wv *waveImpl) {
	if wv == ps.defaultWave {
		return
	}
	ps.mu.Lock()
	ps.waves.Remove(wv)
	ps.mu.Unlock()
	ps.defaultWave.state.DecrementReference()
	wavePool.Release(ps.defaultWave)
}

// closeAll starts the pool's Drain: NewWave panics from here on, and every
// wave is closed, the default wave included (POOL DRAIN IS PUBLIC AND
// CLOSES EVERY WAVE, PN 2026-10-22). A listed wave is not yet Done, so it
// still has a holder and the pin under the lock is safe; the closes run
// with no lock held, since a close can run the wave's Done.
func (ps *poolScope) closeAll() {
	ps.mu.Lock()
	ps.draining = true
	var listed []*waveImpl
	for wv := ps.waves.Front(); wv != nil; wv = ps.waves.Next(wv) {
		wv.AddRef()
		listed = append(listed, wv)
	}
	ps.mu.Unlock()
	for _, wv := range listed {
		if wv.Close() {
			wavePool.Release(wv) // the owner reference
		}
		wavePool.Release(wv)
	}
	if ps.defaultWave.Close() {
		wavePool.Release(ps.defaultWave)
	}
}

// finalDrain drains the pool under the call-again contract, collecting
// errors. Once the pool's ctx is cancelled, a drain on it returns at once;
// the rest of the drain then runs on a ctx without the cancel, after the
// cancel sweep has freed the items resting where no pump reaches them, and
// the start checks free every queued item it reaches unrun.
func (ps *poolScope) finalDrain(poolCtx context.Context, errs []error) []error {
	drainCtx := poolCtx
	for {
		err := Drain(drainCtx)
		if err == nil {
			return errs
		}
		if ps.ctx.Err() != nil && drainCtx == poolCtx {
			//nolint:contextcheck // the rest of the drain must run past the pool's cancel
			drainCtx = context.WithoutCancel(poolCtx)
			ps.sweep()
		}
		ended, cause := endOf(ps.ctx) //nolint:contextcheck // the pool's own cancellation
		if ended == nil || !errors.Is(err, cause) && !errors.Is(err, ended) {
			errs = append(errs, err)
		}
	}
}

// poolTopLevel returns the meta of ctx and its pool's scope; it panics
// unless ctx is a top-level ctx of a pool (check 1, WORKING_NOTES (B)
// DELTA 8: only a pool's top level pumps; a body or handler that needs to
// drive work calls WithPool).
func poolTopLevel(ctx context.Context, what string) (*ctxMeta, *poolScope) {
	m, ok := metaFromContext(ctx)
	if !ok || m.wave == nil {
		panic("streampool: " + what + " needs a pool's ctx (see WithPool)")
	}
	if m.ctxType != topLevelContext {
		panic("streampool: " + what + " called from a " + m.ctxType.String() +
			" context; only a pool's top level may pump it (use WithPool)")
	}
	return m, m.wave.scope
}

// Drain closes every wave of ctx's pool, then runs handlers until every
// wave is done. ctx must be a top-level ctx of the pool. It returns nil
// when the pool is drained, or the next handler error or ctx error: call
// it again to continue. NewWave panics once Drain has started. Submits are
// accepted until their wave is done ([Wave.Close]).
func Drain(ctx context.Context) error {
	_, ps := poolTopLevel(ctx, "Drain")
	ps.closeAll()
	return ps.defaultWave.drain(ctx)
}

// TrySkim runs one handler of any wave of ctx's pool, if one is ready. It does
// not wait for one to become ready. It reports whether one ran. ctx must be a
// top-level ctx of the pool.
func TrySkim(ctx context.Context) (bool, error) {
	_, ps := poolTopLevel(ctx, "TrySkim")
	return ps.defaultWave.trySkimOne(ctx)
}

// TrySkimAll runs every handler of ctx's pool that is ready, without
// waiting for more. ctx must be a top-level ctx of the pool.
func TrySkimAll(ctx context.Context) error {
	_, ps := poolTopLevel(ctx, "TrySkimAll")
	return ps.defaultWave.trySkimAll(ctx)
}

// recordLimiter records p as a permit pool where an item of the pool rests.
func (ps *poolScope) recordLimiter(p *permits.Pool) {
	ps.mu.Lock()
	if ps.limiters == nil {
		ps.limiters = make(map[*permits.Pool]struct{})
	}
	ps.limiters[p] = struct{}{}
	ps.mu.Unlock()
}

// sweep frees the items of a cancelled pool that rest where no pump or
// worker of the pool reaches them (CANCEL SWEEP AT WITHPOOL'S END, PN
// 2026-10-22): at each recorded limiter, it claims each item of the pool,
// as an attempt does, under that limiter's mutex, and then frees the
// claimed items with no lock held, since a Free can run user code. An item
// it cannot claim has an attempt or delivery in flight, whose start check
// frees it; an item that registers after its limiter was walked frees
// itself at its confirm (gateAcquire). It runs once, after the cancel.
//
// It also withdraws the pool's submits resting at Regulator gates, under
// the pool's mutex, which orders before a waiter set's: a gate the pool
// does not own can stay saturated by other pools' work for any time (D1,
// PN 2026-12-07). A rest whose withdrawal loses was taken by a
// notification and stays linked: its Execute unlinks it or rests it again,
// and its confirm then frees it.
func (ps *poolScope) sweep() {
	s := cancelSweep{ps: ps}
	ps.mu.Lock()
	limiters := make([]*permits.Pool, 0, len(ps.limiters))
	for p := range ps.limiters {
		limiters = append(limiters, p)
	}
	for rw := ps.rests.Front(); rw != nil; {
		next := ps.rests.Next(rw)
		if rw.restAt.Withdraw(rw.registration) {
			ps.rests.Remove(rw)
			rw.restAt, rw.registration = nil, rdvq.Registration[permits.Wake]{}
			s.claimed = append(s.claimed, rw)
		}
		rw = next
	}
	ps.mu.Unlock()
	for _, p := range limiters {
		p.VisitAttendants(&s)
	}
	for _, w := range s.claimed {
		w.Free()
	}
}

// cancelSweep is one sweep's visit of the limiters' attendants: it claims
// the items of its pool that rest there.
type cancelSweep struct {
	ps      *poolScope
	claimed []workq.Work
}

// VisitAttendant implements [permits.AttendantVisitor]: it claims the item
// of a resting admission of the pool by taking its attendant's counter from
// zero, as an attempt begins. Under the limiter's mutex the item's demand
// cannot depart, so the item is not recycled meanwhile; an offer after the
// claim is refused, and the Free departs. Other attendants (a top-level
// producer's, a parked body's) are skipped: their waits end with the pool's
// ctx.
func (s *cancelSweep) VisitAttendant(a permits.Attendant) {
	ha, ok := a.(*hintAttendant)
	if !ok || ha.scope != s.ps || !ha.attempts.CompareAndSwap(0, 1) {
		return
	}
	s.claimed = append(s.claimed, ha.work)
}
