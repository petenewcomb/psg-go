// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"time"

	"github.com/petenewcomb/streampool/internal/dll"
	"github.com/petenewcomb/streampool/internal/omnipool"
	"github.com/petenewcomb/streampool/internal/permits"
	"github.com/petenewcomb/streampool/internal/rdvq"
	"github.com/petenewcomb/streampool/internal/timerp"
	"github.com/petenewcomb/streampool/internal/trace"
	"github.com/petenewcomb/streampool/internal/workq"
)

// regulate holds a submit to an op of reg while a grounding of reg is
// saturated (WORKING_NOTES "HOP-BY-HOP BACKPRESSURE", PN 2026-11-30..12-04).
// The waiter's part depends on what it is:
//
//   - a skim handler submitting into its own scope, on that scope's pump, may
//     not wait, since what it waits for may need its own pumping: work rests
//     at the gate as a listener, and a scheduler worker dispatches it when
//     the gate opens (rested is true; the caller neither dispatches nor frees
//     work). A handler's own inner scope is another one, whose top level helps;
//   - any other goroutine at its scope's top level helps: it pumps the scope
//     while it waits;
//   - any other body parks, inside its park bracket (bracket, which may be
//     nil for a waiter that holds no permits).
//
// A body held at the gate teaches its own domain the grounding it waited
// on. The wait is on one member at a time. passed reports that a submit at
// its scope's top level was given the turn, and so goes on without another
// look at the gate. A submit whose deadline has passed gets errExpired where it
// would wait or rest.
func (cm *ctxMeta) regulate(
	ctx context.Context, g gateCheck, work workq.Work, bracket *lazyPark, deadline time.Time,
) (passed, rested bool, err error) {
	m := g.member(nil)
	if m == nil {
		return false, false, nil
	}
	if expired(deadline) {
		return false, false, errExpired
	}
	traceRegion := "ctxMeta.regulate"
	defer trace.StartRegion(ctx, traceRegion).End()
	own := regulatorOf(cm)
	switch {
	case cm.inPumpHandler():
		// First: a handler's submit into its own scope may be top-level for
		// its target wave, but it runs on that scope's pump, which it may be
		// waiting on.
		for m != nil {
			own.learn(m)
			rw := newGateRestWork(g, m, work, cm.wave.scope)
			if rw.rest(m) {
				trace.Logf(ctx, traceRegion, "rests at %v", g.reg)
				return false, true, nil
			}
			rw.release()
			m = g.member(nil)
		}
		return false, false, nil
	case cm.ShouldBlock():
		passed, err = cm.helpAtGate(ctx, g, m, own, bracket, deadline)
		return passed, false, err
	default:
		return false, false, parkAtGate(ctx, g, m, own, bracket, deadline)
	}
}

// helpAtGate is the gate wait of a goroutine that may pump the target wave:
// block-and-help on the closed member's waiter set. It reports whether the
// last wait ended with the turn. A gate wake ends the pump before any
// further handler runs, so no handler runs during a turn; a goroutine that
// leaves its wait to run a handler waits again behind the others.
func (cm *ctxMeta) helpAtGate(
	ctx context.Context, g gateCheck, m *backlog, own *Regulator, bracket *lazyPark, deadline time.Time,
) (bool, error) {
	s := skimSessionPool.Get()
	defer skimSessionPool.Release(s)
	s.Begin(&cm.wave.scope.workQueue)
	defer s.End()
	for {
		own.learn(m)
		turn, err := cm.helpOnce(ctx, g, s, m, bracket, deadline)
		next, done := g.leave(m, turn, err)
		if done {
			return turn, err
		}
		if expired(deadline) {
			return false, errExpired
		}
		m = next
	}
}

// helpOnce is one wait of helpAtGate, shown in the scopes around it, also while a handler
// runs.
func (cm *ctxMeta) helpOnce(
	ctx context.Context, g gateCheck, s *workq.Session[hint], m *backlog, bracket *lazyPark, deadline time.Time,
) (turn bool, err error) {
	g.scope.showWait(m)
	defer g.scope.hideWait(m)
	turn, _, err = cm.wave.blockAndHelp(ctx, s, deadline, m, bracket)
	return turn, err
}

// parkAtGate is the gate wait of a body: park on the closed member's
// waiter set, with the park bracket open, until the gate opens, ctx ends or
// deadline passes.
func parkAtGate(
	ctx context.Context, g gateCheck, m *backlog, own *Regulator, bracket *lazyPark, deadline time.Time,
) error {
	if bracket != nil {
		bracket.Secure()
	}
	ctxDone := waitDone(ctx)
	timer := deadlineTimer(deadline)
	defer timerp.Put(timer)
	timeout := timerCh(timer)
	selectFn := func(ch <-chan permits.Wake) (permits.Wake, bool) {
		select {
		case n := <-ch:
			return n, true
		case <-ctxDone:
			return permits.Wake{}, false
		case <-timeout:
			return permits.Wake{}, false
		}
	}
	for {
		own.learn(m)
		m.park()
		g.scope.showWait(m)
		_, turn := m.bodies.WaitFunc(m.saturated, selectFn)
		g.scope.hideWait(m)
		m.unpark(turn)
		err := ctx.Err()
		next, done := g.leave(m, turn, err)
		if done {
			return err
		}
		if expired(deadline) {
			return errExpired
		}
		m = next
	}
}

// gateCheck is what a submit waits on (PN 2026-12-06): its op's Regulator,
// with the members it learned, and, for a skim submit, the waiting party's
// scope's skim backlog as the first hop. scope is the waiting party's scope: a
// learned skim backlog of another scope is skipped (scope-local, WORKING_NOTES
// "ROOT CAUSE, RESTATED").
type gateCheck struct {
	reg   *Regulator
	scope *runScope
	skim  bool
	// intake marks a top-level submit that may wait and help: it waits also
	// while bodies are parked at a grounding (backlog.holdsIntake).
	intake bool
	// from is the submitter's meta until needed is known.
	from *ctxMeta
	// needed marks a submit that the instance of a [NewFunnel] may wait for: it does
	// not wait for those that wait for the instance (ctxMeta.needed).
	needed bool
}

// needed reports whether a submit from cm comes from an accumulate, a flush or a skim
// handler, or from the top level or a body of a scope that one of them waits for, at any
// distance. The walk goes through the scopes: a scope's top level and its bodies hold up the
// body that opened it.
func (cm *ctxMeta) needed() bool {
	for m := cm; m != nil; {
		if m.accum.queue != nil || m.accum.flush || m.pumpHandler {
			return true
		}
		next := m.syncParent()
		if next == nil && m.wave != nil {
			next = m.wave.scope.meta.parent
		}
		m = next
	}
	return false
}

// gate is the gate check of a submit of work, from cm, to an op of reg: the
// waiting party is the submitter, in its own scope (see party).
func (cm *ctxMeta) gate(reg *Regulator, work workq.Work) gateCheck {
	_, skim := work.(*skimPostWork)
	_, rs := cm.party()
	return gateCheck{reg: reg, scope: rs, skim: skim, from: cm}
}

// member returns a closed grounding the submit waits on, or nil; turn is the
// backlog where the submit has the turn, or nil.
func (g *gateCheck) member(turn *backlog) *backlog {
	b := g.reg.closed(g.scope, g.skim, g.intake, g.needed, turn)
	if b != nil && b.instances && g.from != nil {
		g.needed, g.from = g.from.needed(), nil
		if g.needed {
			b = g.reg.closed(g.scope, g.skim, g.intake, true, turn)
		}
	}
	return b
}

// leave ends a wait at b, where the submit was given the turn or not, and
// returns the grounding to wait at next, or done: the gate is passed, or err
// ends the submit. The turn ends here either way. A submit that has the turn
// at b but must wait at another member gives it up.
func (g *gateCheck) leave(b *backlog, turn bool, err error) (next *backlog, done bool) {
	if turn {
		defer b.endTurn()
	} else {
		b = nil
	}
	if err != nil {
		return nil, true
	}
	next = g.member(b)
	return next, next == nil
}

// inPumpHandler reports whether cm runs inside a skim handler on a pump of
// its own scope: a handler's per-item meta of that scope on the synchronous
// chain. A handler's own Run starts another scope, whose submits help
// rather than rest (that scope cannot depend on the handler's, PN
// 2026-12-06), so the walk stops at the first meta of another scope.
func (cm *ctxMeta) inPumpHandler() bool {
	start, rs := cm.party()
	for m := start; m != nil; m = m.syncParent() {
		if m.wave != nil && m.wave.scope != rs {
			return false
		}
		if m.pumpHandler {
			return true
		}
	}
	return false
}

// gateRestWork is a dispatch resting at a closed Regulator gate: a listener
// in a closed member's waiter set. When the member gives it the turn,
// the listener hands it to the scheduler; the worker re-checks the gate,
// rests again if another member is closed, and otherwise runs the inner
// dispatch.
//
// While it rests it is linked on its scope's rest list, so that the scope's
// cancel sweep can withdraw it ([runScope.sweep]); the list, restAt and
// registration are guarded by the scope's mutex.
//
// It holds a reference on gate.scope, the submitter's scope, until it passes
// the gate or is freed: it may rest at that scope's skim backlog, and for an
// upward submit nothing else keeps that scope from being recycled.
type gateRestWork struct {
	workq.WorkItem
	dll.Links[*gateRestWork]
	gate   gateCheck
	member *backlog
	inner  workq.Work
	// scope is the scope of the inner work's wave: the one whose cancel
	// frees it.
	scope *runScope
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

func newGateRestWork(g gateCheck, m *backlog, inner workq.Work, rs *runScope) *gateRestWork {
	g.from, g.needed = nil, true // only a handler's submit rests
	g.scope.AddRef()             // the submitter runs in the scope, so the count is not zero
	rw := gateRestWorkPool.Get()
	rw.gate, rw.member, rw.inner, rw.scope = g, m, inner, rs
	rw.Init()
	return rw
}

var gateRestWorkPool = omnipool.For[gateRestWork]()

// Reset implements [omnipool.Resetter].
func (rw *gateRestWork) Reset() {
	if rw.Linked() {
		panic("streampool: gateRestWork recycled on its scope's rest list")
	}
	*rw = gateRestWork{}
}

// rest registers the work as a listener at m and reports whether it stands.
// A standing rest is linked on its scope's rest list with its registration,
// then confirmed against the scope's cancel (register-then-confirm): a sweep
// that ran before the link has passed it by, so a rest of a cancelled scope
// withdraws itself and frees the inner work. Its own withdrawal can lose to
// a notification, which hands the work back to Execute; either way the
// work is no longer the caller's.
//
// The registration is made under the scope's mutex: a notification may take
// it at once and run Execute on another goroutine, whose own sections
// (leaveRests, the next rest) then follow this one, so a link never lands
// after the work has moved on. The order, scope mutex before a waiter set's
// lock, is the sweep's; Receive takes neither.
func (rw *gateRestWork) rest(m *backlog) bool {
	waiters := &m.bodies
	rs := rw.scope
	rs.mu.Lock()
	reg, standing := waiters.Listen(m.saturated, rw)
	if !standing {
		rs.mu.Unlock()
		return false
	}
	if !rw.Linked() {
		rs.rests.PushBack(rw)
	}
	rw.restAt, rw.registration = waiters, reg
	if rs.ctx.Err() == nil || !waiters.Withdraw(reg) {
		rs.mu.Unlock()
		return true
	}
	rs.rests.Remove(rw)
	rs.mu.Unlock()
	rw.Free()
	return true
}

// leaveRests unlinks the work from its scope's rest list: it passed the gate.
func (rw *gateRestWork) leaveRests() {
	rs := rw.scope
	rs.mu.Lock()
	if rw.Linked() {
		rs.rests.Remove(rw)
	}
	rw.restAt, rw.registration = nil, rdvq.Registration[permits.Wake]{}
	rs.mu.Unlock()
}

// Receive implements [rdvq.Recipient]. It runs on the notifying goroutine,
// possibly under the grounding's own lock: it only hands the work to the
// scheduler.
func (rw *gateRestWork) Receive(permits.Wake) {
	defaultPool.ForceFresh(rw)
}

// release recycles a gateRestWork that never rested; the inner work stays the
// caller's.
func (rw *gateRestWork) release() {
	rw.leaveGate()
	gateRestWorkPool.Release(rw)
}

// leaveGate drops the reference on the submitter's scope: the work touches
// no grounding after it.
func (rw *gateRestWork) leaveGate() {
	if rs := rw.gate.scope; rs != nil {
		rw.gate.scope = nil
		runScopePool.Release(rs)
	}
}

// Execute re-checks the gate on a scheduler worker, until it passes; after
// that it is the inner work's own retry.
func (rw *gateRestWork) Execute(ctx context.Context, ex workq.Execution) error {
	if rw.passed {
		return rw.inner.Execute(ctx, ex)
	}
	for turn := true; ; turn = false { // the wake that delivered it gave it the turn
		m, passed := rw.gate.leave(rw.member, turn, nil)
		if passed {
			rw.leaveRests()
			rw.leaveGate()
			rw.passed = true
			return rw.inner.Execute(ctx, ex)
		}
		rw.member = m
		if rw.rest(m) {
			return nil // rests again; the next clearing delivers it
		}
	}
}

// Free frees the inner work and recycles rw.
func (rw *gateRestWork) Free() {
	rw.leaveGate()
	rw.inner.Free()
	gateRestWorkPool.Release(rw)
}
