// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"time"

	"github.com/petenewcomb/streampool/internal/permits"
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
			rw := newGateRestWork(g, m, work)
			if m.SaturationWaiters().ListenFunc(m.Saturated, rw.fireFn) {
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

// gate is the gate check of a submit of work, from cm, to an op of reg.
// cm's wave is the target's, so its pool is the submitting party's (check
// 2).
func (cm *ctxMeta) gate(reg *Regulator, work workq.Work) gateCheck {
	_, skim := work.(*skimPostWork)
	return gateCheck{reg: reg, pool: cm.wave.scope, skim: skim}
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
	var ps *poolScope
	if cm.wave != nil {
		ps = cm.wave.scope
	}
	for m := cm; m != nil; m = m.syncParent() {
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
type gateRestWork struct {
	workq.WorkItem
	gate   gateCheck
	member grounding
	inner  workq.Work
	fireFn func(permits.Wake)
	// passed records that the dispatch went through the gate. The gate
	// belongs to the submit, once: the inner work may register at a permit
	// pool and come back by its relay, and an admission that holds a
	// reservation must reach its claim, not wait at the gate again.
	passed bool
}

func newGateRestWork(g gateCheck, m grounding, inner workq.Work) *gateRestWork {
	rw := &gateRestWork{gate: g, member: m, inner: inner}
	rw.Init()
	rw.fireFn = rw.fire
	return rw
}

// fire runs on the notifying goroutine, possibly under the grounding's own
// lock: it only hands the work to the scheduler.
func (rw *gateRestWork) fire(permits.Wake) {
	defaultPool.ForceFresh(rw)
}

// release drops a gateRestWork that never rested; the inner work stays the
// caller's.
func (rw *gateRestWork) release() { rw.inner = nil }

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
			rw.passed = true
			countUnstarted(rw.inner)
			return rw.inner.Execute(ctx, ex)
		}
		rw.member = m
		if m.SaturationWaiters().ListenFunc(m.Saturated, rw.fireFn) {
			return nil // rests again; the next clearing delivers it
		}
	}
}

// Free frees the inner work.
func (rw *gateRestWork) Free() {
	if rw.inner != nil {
		rw.inner.Free()
		rw.inner = nil
	}
}
