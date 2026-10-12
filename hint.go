// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"sync/atomic"

	"github.com/petenewcomb/streampool/internal/permits"
	"github.com/petenewcomb/streampool/internal/rdvq"
	"github.com/petenewcomb/streampool/internal/workq"
)

// hint is the wake value the work queues of this package carry
// ([workq.Notification]): the permit pool's completion wake, with the
// gated work item it enables beside it. The pool stays payload-ignorant;
// the item is attached by the item's own attendant ([hintAttendant]) as
// the wake passes through it. Settlement is the embedded wake's: a start
// consumes it, everything else forwards it. The zero value is valueless.
type hint struct {
	permits.Wake
	work workq.Work
}

// Item implements [workq.Carrier].
func (n hint) Item() workq.Work { return n.work }

// relaying is the execution of a driver that permits registering: a
// controller's, or a nested dispatch's registering try, whose relay is
// typed on this package's wake. The plain inline driver offers none.
type relaying interface {
	Relay() (*rdvq.Listener[hint], workq.Work)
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
// refused, which the pool handles honestly (the rank declines, its balance
// is lendable), and the attempt in flight re-checks before it lets go
// (decline). A delivery the queue keeps for a later pass keeps the count
// held, so an item is kept at most once. Signed so an under- or overflow
// is visible rather than wrapping into a plausible count.
type hintAttendant struct {
	attempts atomic.Int32
	relay    *rdvq.Listener[hint]
	work     workq.Work
	unavail  func() bool // the driving queue's availability, nil if never absent
}

// Absent reports whether the item's queue
// has no parking pump that is not executing a body.
func (a *hintAttendant) Absent() bool { return a.unavail != nil && a.unavail() }

// arm makes the attendant the wake target of every registered rank in hs,
// stamping it from the driving execution on the first arm. The relay and
// the item are constant for the item's life at the pool, so the stamp is
// written once, before the first install publishes it under a pool mutex,
// and a deliverer reading it under its own pool's mutex sees a settled
// value. A driver without a relay (the plain inline driver) arms nothing:
// the actively cycling driver is the attendance.
func (a *hintAttendant) arm(ex workq.Execution, hs []*heldPermit) {
	r, ok := ex.(relaying)
	if !ok {
		return
	}
	relay, work := r.Relay()
	switch {
	case a.relay == nil:
		a.relay, a.work = relay, work
		if pu, ok := ex.(interface{ ProbeUnavailable() func() bool }); ok {
			a.unavail = pu.ProbeUnavailable()
		}
	case a.relay != relay || a.work != work:
		panic("streampool: hint attendant re-armed for another queue or item")
	}
	armRegistered(hs, a)
	if np, ok := ex.(interface{ ProbeNotePool(any, func()) }); ok {
		for _, h := range hs {
			if h.state == holdRegistered {
				np.ProbeNotePool(h.pool, h.pool.ProbeEvaluate)
			}
		}
	}
}

// Notify implements [permits.Attendant]. Runs under the firing pool's
// mutex. The queue's report is the pool's: landed when a party is bound to
// attempt the item, else the rank declines and the wake dies with the
// report; a queue that kept the item for its next pass leaves the count
// held for that pass.
func (a *hintAttendant) Notify(n permits.Wake) bool {
	if a.attempts.Add(1) != 1 {
		// An attempt is in flight and will re-check; the offer is refused.
		return false
	}
	return a.relay.Notify(hint{Wake: n, work: a.work})
}

// own begins an attempt: a delivered attempt already holds the counter, any
// other takes it if nobody holds it. Reports whether this attempt is the
// counter's owner; a non-owner (a delivery is in flight elsewhere) attempts
// nothing.
func (a *hintAttendant) own(ex workq.Execution) bool {
	return ex.Delivered() || a.attempts.CompareAndSwap(0, 1)
}

// decline ends an owner's attempt that could not start and reports whether
// it must attempt again: an offer refused during the attempt filled a rank,
// and only this attempt re-presents it. One re-attempt per refused offer.
// Once the count reaches zero the item is the pool's to deliver, and the
// attempt touches it no more.
func (a *hintAttendant) decline() bool {
	return a.attempts.Add(-1) != 0
}

// reset clears the attendant with its handle; no offer can arrive (the
// demand departed) and no attempt is in flight.
func (a *hintAttendant) reset() {
	a.attempts.Store(0)
	a.relay, a.work, a.unavail = nil, nil, nil
}
