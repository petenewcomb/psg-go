// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"sync/atomic"

	"github.com/petenewcomb/streampool/internal/permits"
	"github.com/petenewcomb/streampool/internal/workq"
)

// hint is the wake value the work queues of this package carry
// ([workq.Notification]): the permit pool's completion wake, with the
// gated work item it enables beside it. The pool stays payload-ignorant;
// the item is attached by the item's own attendant ([hintAttendant]) as
// the wake passes through it. Settlement is the embedded wake's: a start
// consumes it, everything else forwards it. A hint with an item and no wake
// carries a fresh item of a scope's queue (runScope.Init). The zero value is
// valueless.
type hint struct {
	permits.Wake
	work workq.Work
}

// Item implements [workq.Notification].
func (n hint) Item() workq.Work { return n.work }

// relaying is the execution of a driver that permits registering: a
// controller's, or a nested dispatch's registering try, whose relay is
// typed on this package's wake. The plain inline driver offers none.
type relaying interface {
	Relay() (*workq.Relay[hint], workq.Work)
}

// hintAttendant is a gated work item's attendant at the permit pool, one
// per admission on the head handle and shared by every rank of a joint
// admission. A completing fill fires it; it wraps the pool's wake as a
// [hint] carrying the item and relays it through the driving queue.
//
// attempts counts the item's attempts and offers so that one attempt at a
// time runs under one delivery: zero is nobody attempting, one an attempt
// or a delivery in flight, and above one the offers refused during it. An
// offer that finds the counter at zero wins and relays; any other offer is
// refused (the report is deaf), and the attempt in flight re-checks before
// it lets go (tryEndAttempt). A delivery the queue keeps for a later pass keeps the count
// held, so an item is kept at most once. Signed so an under- or overflow
// is visible rather than wrapping into a plausible count.
//
// scope is the scope the item belongs to (its wave's), whose cancel sweep
// claims the item while it rests ([runScope.sweep]); stamped with relay
// and work.
type hintAttendant struct {
	attempts atomic.Int32
	relay    *workq.Relay[hint]
	work     workq.Work
	scope    *runScope
}

// Absent reports whether the item's queue, the relay's, is not responsive.
func (a *hintAttendant) Absent() bool { return !a.relay.Responsive() }

// arm makes the attendant the wake target of every registered rank from the
// admission's head handle up to h, the rank the attempt stopped at. The first
// arm stamps it from the driving execution and the item's scope. The relay, the
// item and its scope are constant for the item's life at the pool, so the stamp
// is written once, before the first install publishes it under a pool mutex, and
// a deliverer reading it under its own pool's mutex sees a settled value. A
// driver without a relay (the plain inline driver) arms nothing: the actively
// cycling driver is the attendance.
func (a *hintAttendant) arm(ex workq.Execution, rs *runScope, h, head *heldPermit) {
	if !a.prepare(ex, rs) {
		return
	}
	relay := a.relay
	// The ranks below h are covered. A rank this attempt registered deferred
	// is armed already.
	switch {
	case h.armed:
		h.armed = false
	case h.state == holdRegistered:
		h.demand.Ask(a)
	}
	h.armBelow(head, a)
	// The item postponed an admission at each registered rank's pool, so
	// each pool is told when the queue's responsiveness changes, and the
	// item's scope records it for its cancel sweep.
	for r := head; ; r = r.next {
		if r.state == holdRegistered {
			relay.WatchResponsiveness(r.pool)
			rs.recordLimiter(r.pool)
		}
		if r == h {
			return
		}
	}
}

// Notify implements [permits.Attendant]. Runs under the firing pool's
// mutex. The queue's report is the pool's: landed when a party is bound to
// attempt the item, else the report is deaf and the wake dies with it; a
// queue that kept the item for its next pass leaves the count
// held for that pass.
func (a *hintAttendant) Notify(n permits.Wake) bool {
	if a.attempts.Add(1) != 1 {
		// An attempt is in flight and will re-check; the offer is refused.
		return false
	}
	return a.relay.Notify(hint{Wake: n, work: a.work})
}

// prepare stamps the attendant with the relaying execution's queue, item
// and scope, and reports whether ex relays; an attendant is stamped once.
func (a *hintAttendant) prepare(ex workq.Execution, rs *runScope) bool {
	r, ok := ex.(relaying)
	if !ok {
		return false
	}
	relay, work := r.Relay()
	switch {
	case a.relay == nil:
		a.relay, a.work, a.scope = relay, work, rs
	case a.relay != relay || a.work != work || a.scope != rs:
		panic("streampool: hint attendant re-armed for another queue, item or scope")
	}
	return true
}

// tryBeginAttempt begins an attempt: a delivered attempt already holds the
// counter, any other takes it if nobody holds it. Reports whether the
// attempt began; one that did not (a delivery is in flight elsewhere)
// attempts nothing.
func (a *hintAttendant) tryBeginAttempt(ex workq.Execution) bool {
	return ex.Delivered() || a.attempts.CompareAndSwap(0, 1)
}

// tryEndAttempt ends an attempt that could not start and reports whether it
// ended. It does not end when an offer was refused during the attempt: that
// offer filled a rank, and only this attempt re-presents it, so the attempt
// runs again. One re-attempt per refused offer. Once the attempt ends the
// item is the pool's to deliver, and the attempt touches it no more.
func (a *hintAttendant) tryEndAttempt() bool {
	return a.attempts.Add(-1) == 0
}

// reset clears the attendant with its handle; no offer can arrive (the
// demand departed) and no attempt is in flight.
func (a *hintAttendant) reset() {
	a.attempts.Store(0)
	a.relay, a.work, a.scope = nil, nil, nil
}
