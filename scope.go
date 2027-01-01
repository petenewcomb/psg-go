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

	"github.com/petenewcomb/streampool/internal/dll"
	"github.com/petenewcomb/streampool/internal/omnipool"
	"github.com/petenewcomb/streampool/internal/pacer"
	"github.com/petenewcomb/streampool/internal/permits"
	"github.com/petenewcomb/streampool/internal/rdvq"
	"github.com/petenewcomb/streampool/internal/workq"
)

// Run runs fn in a new scope and returns when every wave of the
// scope is done. The ctx fn receives is the scope's top-level ctx: it creates
// waves ([NewWave]), dispatches into them, and pumps the scope ([TrySkim],
// [TrySkimAll], [Drain], [Wave.Drain]). A dispatch from it with no op.In
// goes to the scope's default wave. Every goroutine that uses the scope's ctx
// must be done with it before fn returns. The scope's ctx is cancelled when ctx is,
// and when Run returns.
//
// Several goroutines may use the scope's ctx at the same time. Each then runs
// skim handlers in its submits, skims and drains, so handlers can run at the
// same time, and results that were submitted one after another can be handled
// out of order. With one goroutine at a time, neither happens.
//
// After fn returns, Run drains the scope: it closes every wave and runs
// handlers until all of them are done. It returns fn's error and every
// handler error that no drain inside fn returned, joined. If the scope's ctx
// is cancelled, work that has not started is freed without running, and
// Run returns the cancellation's cause joined with the other errors.
//
// If fn, or a handler that Run runs, panics or calls [runtime.Goexit],
// Run does not wait: it cancels the scope's ctx with the cause
// [ErrTerminated], frees the work that has not started, and lets the panic
// or Goexit go on. Bodies that are running keep running until they return, and
// what they submit is refused with that error. As at a cancellation, a funnel
// still flushes the values that it holds.
//
// A body or skim handler that needs to drive work of its own calls Run
// with its ctx: the inner scope is independent of the outer one, which waits
// for it.
//
// Run waits before it calls fn while the process is saturated: work that has
// started goes before new work. It waits while submits wait inside another scope that was opened
// in the same scope as this one (or outside any scope, as this one), at a bottleneck that scopes
// from this place in the code have waited at, and while the processors are never idle.
// So a server that opens a scope for each request lets in as many as it can
// work on. The time from the call to the start of fn is the time that the call waited. If ctx is
// cancelled meanwhile, fn does not run, and Run returns the cancellation's cause.
// [TryRun] waits no longer than a deadline.
//
// Do not call Run with a context from outside if work that is already running
// waits for the result, for example through a request to your own server: Run can
// then wait for that work. If you cannot avoid that, use TryRun. In a body or a handler,
// call Run with its ctx.
//
// opts can name the call's [Regulator], which learns the bottlenecks, with [RegulatedBy] and
// [RegulatedAtCaller]; by default it is that of the place of the call. Use a [Runner] for a
// call with limits.
//
// Run nests, like any call, and all work in it has ended when it returns. So the
// scope is where the context of work belongs: its cancellation, the flow around it
// ([WithFlow]), which also a funnel's flush sees, and its errors. If errors must reach
// the code that has a piece of work, give that work a scope of its own: the waves of one
// scope share their errors. Use waves in one scope where joins have to overlap.
func Run(ctx context.Context, fn func(ctx context.Context) error, opts ...RegulationOption) error {
	reg, _ := resolveSite(opts)
	_, err := run(ctx, Forever, fn, reg, nil)
	return err
}

// TryRun is [Run] that waits no longer than deadline before it calls fn (see [Forever]). It
// returns false and no error if fn did not run because the deadline passed. The
// deadline does not apply to fn.
func TryRun(
	ctx context.Context, deadline time.Time, fn func(ctx context.Context) error, opts ...RegulationOption,
) (bool, error) {
	reg, _ := resolveSite(opts)
	return run(ctx, deadline, fn, reg, nil)
}

// run is Run for the Regulator reg with the admission limits, which it frees, or nil. ran
// reports whether fn was called.
func run(
	ctx context.Context, deadline time.Time, fn func(ctx context.Context) error, reg *Regulator, limits *heldPermit,
) (ran bool, err error) {
	at, needed := &rootEntry, false
	var own *Regulator
	var up *runScope
	var bracket *lazyPark
	if m, ok := metaFromContext(ctx); ok && m.wave != nil {
		m.vetNotExpiredPin()
		up = m.wave.scope
		at, needed, own = &up.inner, m.needed(), regulatorOf(m)
		bracket = newLazyPark(m)
		defer bracket.end(ctx)
		if limits != nil {
			limits = limits.within(m.currentHeldPermit())
		}
	}
	err = at.enter(ctx, own, reg, needed, bracket, deadline)
	if limits == nil {
		bracket.unpark(ctx) // fn runs under the caller's permits
	}
	if err != nil {
		limits.free()
		if err == errExpired { //nolint:errorlint // a sentinel that is never wrapped
			err = nil
		}
		return false, err
	}

	rs := runScopePool.Get()
	rs.entry, rs.needed, rs.reg, rs.up = at, needed, reg, up
	if up != nil {
		up.AddRef()
	}
	scopeCtx, meta := rs.open(ctx, limits)
	drained := false
	//nolint:contextcheck // frees queued work unrun, whatever ctx fn had
	defer func() {
		if !drained {
			rs.terminate()
		}
		at.returned(reg, needed)
		pacer.NewWorkDone()
	}()

	if limits != nil {
		if up != nil {
			bracket.Secure() // what limits needs of the caller's, it takes anew
			up.showWait(&reg.permitWaiting)
		}
		err := limits.admit(scopeCtx, bracket, deadline)
		if up != nil {
			up.hideWait(&reg.permitWaiting)
		}
		if err != nil {
			_ = rs.finalDrain(scopeCtx, nil) // nothing was submitted
			drained = true
			rs.close(meta)
			if err == errExpired { //nolint:errorlint // a sentinel that is never wrapped
				return false, nil
			}
			return false, err
		}
	}

	var errs []error
	if err := fn(scopeCtx); err != nil {
		errs = append(errs, err)
	}
	errs = rs.finalDrain(scopeCtx, errs)
	drained = true
	// FINAL DRAIN ERRORS (PN 2026-10-22): once the scope's ctx has ended,
	// every error that is its cause or its Err is dropped, and the cause
	// leads the rest.
	ended, cause := endOf(scopeCtx)
	rs.close(meta)
	if ended != nil {
		kept := errs[:0]
		for _, e := range errs {
			if !errors.Is(e, cause) && !errors.Is(e, ended) {
				kept = append(kept, e)
			}
		}
		errs = append([]error{cause}, kept...)
	}
	return true, errors.Join(errs...)
}

// endOf returns ctx's Err and Cause, both nil if it is not cancelled. The
// lookup of a cause makes ctx's own cancel context.
func endOf(ctx context.Context) (ended, cause error) {
	if ended = ctx.Err(); ended != nil {
		cause = context.Cause(ctx)
	}
	return ended, cause
}

// runScope is a scope's internal object (WORKING_NOTES (B) DELTA 1,
// PN 2026-10-18): it owns the scope's work queue, which every wave of the
// scope shares, the scope's default wave, and the list of its other waves. It
// is pooled and reference-counted: Run holds a reference for its call,
// and each wave from its creation to its recycle, so the queue outlives
// every item that can reach it (items count against their wave, and an
// item resting at a permit pool attends through the queue's relay). Init
// brings the queue up once per allocation (it is never re-Inited); Reset
// asserts it drained.
type runScope struct {
	omnipool.StrongRefCounter

	// entry is where the scope was opened, and reg and needed say in which line of it.
	// They and up, the scope around this one, or nil, are set from the start to Reset.
	entry  *entry
	reg    *Regulator
	needed bool
	up     *runScope

	// inner is where scopes are opened in this one.
	inner entry

	// workQueue is the scope's pump: skim work submitted to any wave of the
	// scope lands here and is driven by whoever skims, drains, or helps.
	workQueue workq.Accepted[hint]

	// ctx is the ctx that fn receives, from open to close. It is cancelled when
	// Run's ctx is, and at close. Every start checks it.
	ctx context.Context //nolint:containedctx // the scope's cancellation, read by every start

	// terminated is set when a panic or Goexit ends the scope.
	terminated atomic.Bool

	// meta is the scope meta, the scope's top-level ctx's, from open to
	// close; its parent is the outer extent's meta (nil for a scope opened
	// outside any framework ctx), through which check 2 finds the scope's
	// ancestors.
	meta *ctxMeta

	// defaultWave is the wave a dispatch from the scope's ctx without op.In
	// goes to. Each other wave holds a reference on it until its own Done,
	// so the default wave is Done only when every wave of the scope is
	// (POOL DRAIN = DRAIN OF THE DEFAULT WAVE, PN 2026-10-22).
	defaultWave *waveImpl

	// flow is the rider chain of the scope's ctx, while Run runs. The extent that
	// Run is called in covers it. It is set and cleared under mu.
	flow atomic.Pointer[flowRiderNode]

	// itemMark marks the values in flow that belong to the item of the accumulate that
	// the scope was opened in. Zero if it was opened elsewhere.
	itemMark uint64

	// unskimmed counts the scope's skim values that wait for their handler to
	// start: from just before the accept onto the queue until a pump takes
	// the value (its handler starts) or it is freed unrun (UNSKIMMED, PN
	// 2026-10-18). It is the scope's skim grounding: saturated above one
	// (one ready while the pump works, a second is backlog), the first hop of every
	// skim submit, and learned by a domain whose body waits on it; only the scope's own parties wait on
	// it (scope-local, PN 2026-12-06).
	unskimmed backlog

	// mu guards waves and draining. waves lists the scope's waves other
	// than the default one, from NewWave to their Done, so the scope's Drain
	// can close them all. draining is set when the scope's Drain starts;
	// NewWave panics after.
	mu       sync.Mutex
	waves    dll.List[*waveImpl]
	draining bool

	// limiters are the permit pools where an item of the scope registered a
	// demand with its attendant armed: where its cancel sweep looks for
	// resting items (CANCEL SWEEP AT WITHPOOL'S END, PN 2026-10-22).
	// Guarded by mu.
	limiters map[*permits.Pool]struct{}

	// rests lists the scope's submits resting at Regulator gates, where its
	// cancel sweep withdraws them. Guarded by mu.
	rests dll.List[*gateRestWork]
}

var runScopePool = omnipool.ForRefCounted[runScope]()

// Init brings up the warm queue once per physical allocation
// ([omnipool.Initer]).
func (rs *runScope) Init() {
	rs.workQueue.Init(nil, func(w workq.Work) hint { return hint{work: w} })
	rs.unskimmed.init(rs)
}

// Reset recycles the scope at its last reference ([omnipool.Resetter]); the
// queue's Reset asserts that it drained. It must not touch the embedded
// counter.
func (rs *runScope) Reset() {
	rs.workQueue.Reset()
	if n := rs.unskimmed.count.Load(); n != 0 {
		panic(fmt.Sprintf("streampool: scope recycled with %d values unskimmed", n))
	}
	rs.unskimmed.resetWaiters()
	if rs.unskimmed.turn.Load() {
		panic("streampool: scope recycled while a party has the turn at its skim backlog")
	}
	if rs.waves.Front() != nil {
		panic("streampool: scope recycled with waves listed")
	}
	if rs.rests.Front() != nil {
		panic("streampool: scope recycled with submits resting at a gate")
	}
	if rs.meta != nil {
		unrefMeta(rs.meta) // a terminated scope's, kept for its running bodies
	}
	if rs.inner.waiting.Load() != 0 || rs.inner.queued.Load() != 0 {
		panic("streampool: scope recycled with waiters in the scopes in it")
	}
	up := rs.up
	rs.entry, rs.reg, rs.needed, rs.up = nil, nil, false, nil
	rs.ctx, rs.meta = nil, nil
	rs.terminated.Store(false)
	rs.defaultWave = nil
	rs.draining = false
	clear(rs.limiters)
	rs.itemMark = 0
	if up != nil {
		runScopePool.Release(up)
	}
}

// open creates the default wave and the scope meta, and returns the scope's
// ctx. The scope meta (WITHPOOL'S SCOPE META, PN 2026-10-22) starts a new top
// level: its parent is the source meta (ref-pinned, not a permit root, so a
// park inside a body still finds the body's permits), its wave the default
// wave, and it carries the source's flow riders verbatim with no refs (the
// source's extent covers the whole call). limits is the admission that the scope holds while
// its goroutine runs user code, or nil.
func (rs *runScope) open(src context.Context, limits *heldPermit) (context.Context, *ctxMeta) {
	// The default wave's owner reference goes at its Close (the scope's
	// Drain); Run's own reference keeps it for the call, since the
	// scope meta's wave pointer holds none.
	dw := wavePool.Get()
	dw.AddRef()
	rs.AddRef()
	dw.scope = rs
	rs.defaultWave = dw

	srcMeta, _ := metaFromContext(src)
	if srcMeta != nil {
		srcMeta.vetNotExpiredPin()
	}
	meta := newCtxMeta()
	if limits == nil {
		meta.accounts.Close()
	} else {
		limits.reg = rs.reg
		limits.anchorTo(meta)
		meta.held = limits
	}
	meta.wave = dw
	meta.ctxType = topLevelContext
	meta.parent = srcMeta
	refMeta(srcMeta)
	exEnv := topLevelExEnvPool.Get()
	meta.executionEnvironment = exEnv
	meta.ownsExEnv = true
	if srcMeta != nil {
		if srcMeta.split {
			// In an accumulate. The scope ends before that returns, so the values of the item
			// are true for all work in it. A submit from it to a scope around it goes without
			// them, as one made in the accumulate itself.
			rs.itemMark = itemMarks.Add(1)
			nodeRef(srcMeta.riders)
			meta.ownRiders(markedValues(srcMeta.reads, rs.itemMark, srcMeta.riders))
		} else {
			meta.inheritFlow(srcMeta)
		}
	}
	ctx := metaCtxPool.WithExtent(src, meta)
	meta.selfCtx = ctx
	rs.ctx = ctx
	rs.meta = meta
	rs.flow.Store(meta.riders)
	return ctx, meta
}

// takeFlow returns the rider chain of the scope's ctx, with a reference on it and one on
// each follow-up in it. It is empty once a panic or a Goexit has unwound Run: the
// chain may be gone, and work of the scope can still run.
func (rs *runScope) takeFlow() *flowRiderNode {
	if rs.flow.Load() == nil {
		return nil
	}
	rs.mu.Lock()
	defer rs.mu.Unlock()
	riders := rs.flow.Load()
	nodeRef(riders)
	flowRefRiders(riders)
	return riders
}

// endFlow is called before Run returns or unwinds.
func (rs *runScope) endFlow() {
	rs.mu.Lock()
	rs.flow.Store(nil)
	rs.mu.Unlock()
}

// close ends the scope's extent after the final drain: the scope meta and
// Run's references on the default wave and the scope go. The default
// wave's owner reference went at its Close, in the scope's Drain.
func (rs *runScope) close(meta *ctxMeta) {
	rs.endFlow()
	endLimits(meta)
	rs.meta = nil // ctx stays: a submit after its extent can still count work here
	unrefMeta(meta)
	wavePool.Release(rs.defaultWave)
	runScopePool.Release(rs)
}

// terminate ends the scope of a Run that a panic or a Goexit unwinds, without
// waiting for its running bodies. They hold references on their waves, so the last
// one recycles the scope.
func (rs *runScope) terminate() {
	metaCtxPool.Cancel(rs.ctx, errScopeTerminated) // before terminated: who sees that frees the queue
	rs.terminated.Store(true)
	rs.endFlow()
	rs.meta.cancelNode.Cancel()
	endLimits(rs.meta)
	rs.closeAll()
	rs.sweep()
	rs.freeQueued()
	wavePool.Release(rs.defaultWave)
	runScopePool.Release(rs)
}

// endLimits gives back the permits of a scope's own admission.
func endLimits(meta *ctxMeta) {
	if h := meta.held; h != nil {
		meta.held = nil
		h.free()
		meta.accounts.CloseAndSettle()
	}
}

// freeQueued runs the queue of a terminated scope until it is empty: the start
// checks free every item unrun.
func (rs *runScope) freeQueued() {
	for {
		if ok, err := rs.workQueue.TryExecuteOne(context.Background(), nil); !ok && err == nil {
			return
		}
	}
}

// pumpLeft follows a pump's park that ended in err. The pump can have put back
// a value it was given; once the scope is terminated nobody else would free it.
func (rs *runScope) pumpLeft(err error) {
	if err != nil && rs.terminated.Load() {
		rs.freeQueued()
	}
}

// newWave creates a wave of the scope: listed, holding a reference on the
// scope and, until its own Done, two on the default wave: one on its state, and
// one on the object, so it is not recycled while this wave's Done ends it.
func (rs *runScope) newWave() *waveImpl {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if rs.draining {
		panic("streampool: NewWave after the scope's Drain started")
	}
	wv := wavePool.Get()
	rs.AddRef()
	wv.scope = rs
	// The default wave is Open here (draining is false), so an increment
	// from zero is safe; a failure means a NewWave raced the scope's end.
	if !rs.defaultWave.state.TryIncrementReference() {
		panic("streampool: NewWave after the scope's default wave is done")
	}
	rs.defaultWave.AddRef()
	rs.waves.PushBack(wv)
	return wv
}

// waveDone is the scope's part of a wave's OnDone: it leaves the list and drops its references
// on the default wave. It runs once, in the wave's Done transition, while
// the transition's holder still holds the wave.
func (rs *runScope) waveDone(wv *waveImpl) {
	if wv == rs.defaultWave {
		return
	}
	rs.mu.Lock()
	rs.waves.Remove(wv)
	rs.mu.Unlock()
	rs.defaultWave.state.DecrementReference()
	wavePool.Release(rs.defaultWave)
}

// closeAll starts the scope's Drain: NewWave panics from here on, and every
// wave is closed, the default wave included (POOL DRAIN IS PUBLIC AND
// CLOSES EVERY WAVE, PN 2026-10-22). A listed wave is not yet Done, so it
// still has a holder and the pin under the lock is safe; the closes run
// with no lock held, since a close can run the wave's Done.
func (rs *runScope) closeAll() {
	rs.mu.Lock()
	rs.draining = true
	var listed []*waveImpl
	for wv := rs.waves.Front(); wv != nil; wv = rs.waves.Next(wv) {
		wv.AddRef()
		listed = append(listed, wv)
	}
	rs.mu.Unlock()
	for _, wv := range listed {
		if wv.Close() {
			wavePool.Release(wv) // the owner reference
		}
		wavePool.Release(wv)
	}
	if rs.defaultWave.Close() {
		wavePool.Release(rs.defaultWave)
	}
}

// finalDrain drains the scope under the call-again contract, collecting
// errors. Once the scope's ctx is cancelled, a drain on it returns at once;
// the rest of the drain then runs on a ctx without the cancel, after the
// cancel sweep has freed the items resting where no pump reaches them, and
// the start checks free every queued item it reaches unrun.
func (rs *runScope) finalDrain(scopeCtx context.Context, errs []error) []error {
	drainCtx := scopeCtx
	for {
		err := Drain(drainCtx)
		if err == nil {
			return errs
		}
		if rs.ctx.Err() != nil && drainCtx == scopeCtx {
			//nolint:contextcheck // the rest of the drain must run past the scope's cancel
			drainCtx = context.WithoutCancel(scopeCtx)
			rs.sweep()
		}
		ended, cause := endOf(rs.ctx) //nolint:contextcheck // the scope's own cancellation
		if ended == nil || !errors.Is(err, cause) && !errors.Is(err, ended) {
			errs = append(errs, err)
		}
	}
}

// scopeTopLevel returns the meta of ctx and its scope; it panics
// unless ctx is a top-level ctx of a scope (check 1, WORKING_NOTES (B)
// DELTA 8: only a scope's top level pumps; a body or handler that needs to
// drive work calls Run).
func scopeTopLevel(ctx context.Context, what string) (*ctxMeta, *runScope) {
	m, ok := metaFromContext(ctx)
	if !ok || m.wave == nil {
		panic("streampool: " + what + " needs the ctx of a scope (see Run)")
	}
	if m.ctxType != topLevelContext {
		panic("streampool: " + what + " called from a " + m.ctxType.String() +
			" context; only a scope's top level may pump it (use Run)")
	}
	return m, m.wave.scope
}

// Drain closes every wave of ctx's scope (see [Run]), then runs handlers until every
// wave is done. ctx must be a top-level ctx of the scope. It returns nil
// when the scope is drained, or the next handler error or ctx error: call
// it again to continue. NewWave panics once Drain has started. Submits are
// accepted until their wave is done ([Wave.Close]).
func Drain(ctx context.Context) error {
	_, rs := scopeTopLevel(ctx, "Drain")
	rs.closeAll()
	return rs.defaultWave.drain(ctx)
}

// TrySkim runs one handler of any wave of ctx's scope (see [Run]), if one is ready. It does
// not wait for one to become ready. It reports whether one ran. ctx must be a
// top-level ctx of the scope.
func TrySkim(ctx context.Context) (bool, error) {
	_, rs := scopeTopLevel(ctx, "TrySkim")
	return rs.defaultWave.trySkimOne(ctx)
}

// TrySkimAll runs every handler of ctx's scope (see [Run]) that is ready, without
// waiting for more. ctx must be a top-level ctx of the scope.
func TrySkimAll(ctx context.Context) error {
	_, rs := scopeTopLevel(ctx, "TrySkimAll")
	return rs.defaultWave.trySkimAll(ctx)
}

// recordLimiter records p as a permit pool where an item of the scope rests.
func (rs *runScope) recordLimiter(p *permits.Pool) {
	rs.mu.Lock()
	if rs.limiters == nil {
		rs.limiters = make(map[*permits.Pool]struct{})
	}
	rs.limiters[p] = struct{}{}
	rs.mu.Unlock()
}

// sweep frees the items of a cancelled scope that rest where no pump or
// worker of the scope reaches them (CANCEL SWEEP AT WITHPOOL'S END, PN
// 2026-10-22): at each recorded limiter, it claims each item of the scope,
// as an attempt does, under that limiter's mutex, and then frees the
// claimed items with no lock held, since a Free can run user code. An item
// it cannot claim has an attempt or delivery in flight, whose start check
// frees it; an item that registers after its limiter was walked frees
// itself at its confirm (gateAcquire). It runs once, after the cancel.
//
// It also withdraws the scope's submits resting at Regulator gates, under
// the scope's mutex, which orders before a waiter set's: a gate the scope
// does not own can stay saturated by other scopes' work for any time (D1,
// PN 2026-12-07). A rest whose withdrawal loses was taken by a
// notification and stays linked: its Execute unlinks it or rests it again,
// and its confirm then frees it.
func (rs *runScope) sweep() {
	s := cancelSweep{rs: rs}
	rs.mu.Lock()
	limiters := make([]*permits.Pool, 0, len(rs.limiters))
	for p := range rs.limiters {
		limiters = append(limiters, p)
	}
	for rw := rs.rests.Front(); rw != nil; {
		next := rs.rests.Next(rw)
		if rw.restAt.Withdraw(rw.registration) {
			rs.rests.Remove(rw)
			rw.restAt, rw.registration = nil, rdvq.Registration[permits.Wake]{}
			s.claimed = append(s.claimed, rw)
		}
		rw = next
	}
	rs.mu.Unlock()
	for _, p := range limiters {
		p.VisitAttendants(&s)
	}
	for _, w := range s.claimed {
		w.Free()
	}
}

// cancelSweep is one sweep's visit of the limiters' attendants: it claims
// the items of its scope that rest there.
type cancelSweep struct {
	rs      *runScope
	claimed []workq.Work
}

// VisitAttendant implements [permits.AttendantVisitor]: it claims the item
// of a resting admission of the scope by taking its attendant's counter from
// zero, as an attempt begins. Under the limiter's mutex the item's demand
// cannot depart, so the item is not recycled meanwhile; an offer after the
// claim is refused, and the Free departs. Other attendants (a top-level
// producer's, a parked body's) are skipped: their waits end with the scope's
// ctx.
func (s *cancelSweep) VisitAttendant(a permits.Attendant) {
	ha, ok := a.(*hintAttendant)
	if !ok || ha.scope != s.rs || !ha.attempts.CompareAndSwap(0, 1) {
		return
	}
	s.claimed = append(s.claimed, ha.work)
}
