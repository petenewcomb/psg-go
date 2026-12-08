// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"time"

	"github.com/petenewcomb/streampool/internal/dll"
	"github.com/petenewcomb/streampool/internal/permits"
	"github.com/petenewcomb/streampool/internal/rdvq"
	"github.com/petenewcomb/streampool/internal/trace"
	"github.com/petenewcomb/streampool/internal/workq"
)

// regulate holds a submit to an op of reg while a grounding of reg is
// saturated (WORKING_NOTES "HOP-BY-HOP BACKPRESSURE", PN 2026-11-30..12-04).
// The waiter's part depends on what it is:
//
//   - a skim handler submitting into its own pool, on that pool's pump, may
//     not wait, since what it waits for may need its own pumping: work rests
//     at the gate as a listener, and a scheduler worker dispatches it when
//     the gate opens (rested is true; the caller neither dispatches nor frees
//     work). A handler's own sub-pool is another pool, whose top level helps;
//   - any other goroutine at its pool's top level helps: it pumps the pool
//     while it waits;
//   - any other body parks, inside its park bracket (bracket, which may be
//     nil for a waiter that holds no permits).
//
// A body held at the gate teaches its own domain the grounding it waited
// on. The wait is on one member at a time; whoever leaves a member's waiter
// set while that member is unsaturated wakes the next waiter there (release
// by chain).
func (cm *ctxMeta) regulate(
	ctx context.Context, g gateCheck, work workq.Work, bracket *lazyPark,
) (rested bool, err error) {
	m := g.member()
	if m == nil {
		return false, nil
	}
	traceRegion := "ctxMeta.regulate"
	defer trace.StartRegion(ctx, traceRegion).End()
	own := regulatorOf(cm)
	switch {
	case cm.inPumpHandler():
		// First: a handler's submit into its own pool may be top-level for
		// its target wave, but it runs on that pool's pump, which it may be
		// waiting on.
		for m != nil {
			own.learn(m)
			rw := newGateRestWork(g, m, work, cm.wave.scope)
			if rw.rest(m) {
				trace.Logf(ctx, traceRegion, "rests at %v", g.reg)
				return true, nil
			}
			rw.release()
			m = g.member()
		}
		return false, nil
	case cm.ShouldBlock():
		return false, cm.helpAtGate(ctx, g, m, own)
	default:
		return false, parkAtGate(ctx, g, m, own, bracket)
	}
}

// helpAtGate is the gate wait of a goroutine that may pump the target wave:
// block-and-help on the saturated member's waiter set.
func (cm *ctxMeta) helpAtGate(ctx context.Context, g gateCheck, m grounding, own *Regulator) error {
	s := skimSessionPool.Get()
	defer skimSessionPool.Release(s)
	s.Begin(&cm.wave.scope.workQueue)
	defer s.End()
	for m != nil {
		own.learn(m)
		_, wake, err := cm.wave.blockAndHelp(ctx, s, time.Time{}, m.SaturationWaiters().WaitFunc, m.Saturated)
		// A saturation wake announces state the re-scan re-derives; the
		// forward is the valueless wake's no-op settle.
		wake.Forward()
		next := g.member()
		passChain(m, next)
		if err != nil {
			return err
		}
		m = next
	}
	return nil
}

// parkAtGate is the gate wait of a body: park on the saturated member's
// waiter set, with the park bracket open, until the gate opens or ctx ends.
func parkAtGate(ctx context.Context, g gateCheck, m grounding, own *Regulator, bracket *lazyPark) error {
	if bracket != nil {
		bracket.Secure()
	}
	done := ctx.Done()
	selectFn := func(ch <-chan permits.Wake) (permits.Wake, bool) {
		select {
		case n := <-ch:
			return n, true
		case <-done:
			return permits.Wake{}, false
		}
	}
	for m != nil {
		own.learn(m)
		wake, _ := m.SaturationWaiters().WaitFunc(m.Saturated, selectFn)
		wake.Forward()
		next := g.member()
		passChain(m, next)
		if err := ctx.Err(); err != nil {
			return err
		}
		m = next
	}
	return nil
}

// unstartedCounter is a dispatch whose op counts unstarted ops: a task or an
// accumulate, through any post or scatter wrapper. Skim work is not one.
type unstartedCounter interface {
	countUnstarted()
}

// countUnstarted puts work in its op's unstarted count once it has passed
// its gate.
func countUnstarted(work workq.Work) {
	if c, ok := work.(unstartedCounter); ok {
		c.countUnstarted()
	}
}

// gateCheck is what a submit waits on (PN 2026-12-06): its op's Regulator,
// with the members it learned, and, for a skim submit, the waiting party's
// pool's skim backlog as the first hop. pool is the waiting party's pool: a
// learned skim backlog of another pool is skipped (pool-local, WORKING_NOTES
// "ROOT CAUSE, RESTATED").
type gateCheck struct {
	reg  *Regulator
	pool *poolScope
	skim bool
}

// gate is the gate check of a submit of work, from cm, to an op of reg: the
// waiting party is the submitter, in its own pool (see party).
func (cm *ctxMeta) gate(reg *Regulator, work workq.Work) gateCheck {
	_, skim := work.(*skimPostWork)
	_, pool := cm.party()
	return gateCheck{reg: reg, pool: pool, skim: skim}
}

// member returns a saturated grounding the submit waits on, or nil.
func (g gateCheck) member() grounding { return g.reg.saturatedMember(g.pool, g.skim) }

// passChain wakes the next waiter at left, which the caller just left, if
// left is unsaturated: the release by chain. A caller that moves to another
// member, or passes the gate, leaves left; one that finds left itself
// saturated again (next == left) waits there again and wakes nobody.
func passChain(left, next grounding) {
	if next != left && !left.Saturated() {
		left.SaturationWaiters().Notify(permits.Wake{})
	}
}

// inPumpHandler reports whether cm runs inside a skim handler on a pump of
// its own pool: a handler's per-item meta of that pool on the synchronous
// chain. A handler's own WithPool starts another pool, whose submits help
// rather than rest (that pool cannot depend on the handler's, PN
// 2026-12-06), so the walk stops at the first meta of another pool.
func (cm *ctxMeta) inPumpHandler() bool {
	start, ps := cm.party()
	for m := start; m != nil; m = m.syncParent() {
		if m.wave != nil && m.wave.scope != ps {
			return false
		}
		if m.pumpHandler {
			return true
		}
	}
	return false
}

// gateRestWork is a dispatch resting at a closed Regulator gate: a listener
// in a saturated member's waiter set. When the member's saturation clears,
// the listener hands it to the scheduler; the worker re-checks the gate,
// rests again if another member (or the same) is saturated, and otherwise
// passes the chain on and runs the inner dispatch.
//
// While it rests it is linked on its pool's rest list, so that the pool's
// cancel sweep can withdraw it ([poolScope.sweep]); the list, restAt and
// registration are guarded by the pool's mutex.
//
// It holds a reference on gate.pool, the submitter's pool, until it passes
// the gate or is freed: it may rest at that pool's skim backlog, and for an
// upward submit nothing else keeps that pool's scope from being recycled.
type gateRestWork struct {
	workq.WorkItem
	dll.Links[*gateRestWork]
	gate   gateCheck
	member grounding
	inner  workq.Work
	// scope is the pool of the inner work's wave: the pool whose cancel
	// frees it.
	scope *poolScope
	// restAt and registration are the waiter set it last rested in and that
	// rest's registration, for the sweep's withdrawal.
	restAt       *rdvq.Waiters[permits.Wake]
	registration rdvq.Registration[permits.Wake]
	// passed records that the dispatch went through the gate. The gate
	// belongs to the submit, once: the inner work may register at a permit
	// pool and come back by its relay, and an admission that holds a
	// reservation must reach its claim, not wait at the gate again.
	passed bool
}

func newGateRestWork(g gateCheck, m grounding, inner workq.Work, ps *poolScope) *gateRestWork {
	g.pool.AddRef() // the submitter runs in the pool, so the count is not zero
	rw := &gateRestWork{gate: g, member: m, inner: inner, scope: ps}
	rw.Init()
	return rw
}

// rest registers the work as a listener at m and reports whether it stands.
// A standing rest is linked on its pool's rest list with its registration,
// then confirmed against the pool's cancel (register-then-confirm): a sweep
// that ran before the link has passed it by, so a rest of a cancelled pool
// withdraws itself and frees the inner work. Its own withdrawal can lose to
// a notification, which hands the work back to Execute; either way the
// work is no longer the caller's.
//
// The registration is made under the pool's mutex: a notification may take
// it at once and run Execute on another goroutine, whose own sections
// (leaveRests, the next rest) then follow this one, so a link never lands
// after the work has moved on. The order, pool mutex before a waiter set's
// lock, is the sweep's; Receive takes neither.
func (rw *gateRestWork) rest(m grounding) bool {
	waiters := m.SaturationWaiters()
	ps := rw.scope
	ps.mu.Lock()
	reg, standing := waiters.Listen(m.Saturated, rw)
	if !standing {
		ps.mu.Unlock()
		return false
	}
	if !rw.Linked() {
		ps.rests.PushBack(rw)
	}
	rw.restAt, rw.registration = waiters, reg
	if ps.ctx.Err() == nil || !waiters.Withdraw(reg) {
		ps.mu.Unlock()
		return true
	}
	ps.rests.Remove(rw)
	ps.mu.Unlock()
	rw.Free()
	return true
}

// leaveRests unlinks the work from its pool's rest list: it passed the gate.
func (rw *gateRestWork) leaveRests() {
	ps := rw.scope
	ps.mu.Lock()
	if rw.Linked() {
		ps.rests.Remove(rw)
	}
	rw.restAt, rw.registration = nil, rdvq.Registration[permits.Wake]{}
	ps.mu.Unlock()
}

// Receive implements [rdvq.Recipient]. It runs on the notifying goroutine,
// possibly under the grounding's own lock: it only hands the work to the
// scheduler.
func (rw *gateRestWork) Receive(permits.Wake) {
	defaultPool.ForceFresh(rw)
}

// release drops a gateRestWork that never rested; the inner work stays the
// caller's.
func (rw *gateRestWork) release() {
	rw.inner = nil
	rw.leaveGate()
}

// leaveGate drops the reference on the submitter's pool: the work touches
// no grounding after it.
func (rw *gateRestWork) leaveGate() {
	if ps := rw.gate.pool; ps != nil {
		rw.gate.pool = nil
		poolScopePool.Release(ps)
	}
}

// Execute re-checks the gate on a scheduler worker, until it passes; after
// that it is the inner work's own retry.
func (rw *gateRestWork) Execute(ctx context.Context, ex workq.Execution) error {
	if rw.passed {
		return rw.inner.Execute(ctx, ex)
	}
	for {
		m := rw.gate.member()
		passChain(rw.member, m)
		if m == nil {
			rw.leaveRests()
			rw.leaveGate()
			rw.passed = true
			countUnstarted(rw.inner)
			return rw.inner.Execute(ctx, ex)
		}
		rw.member = m
		if rw.rest(m) {
			return nil // rests again; the next clearing delivers it
		}
	}
}

// Free frees the inner work.
func (rw *gateRestWork) Free() {
	rw.leaveGate()
	if rw.inner != nil {
		rw.inner.Free()
		rw.inner = nil
	}
}
