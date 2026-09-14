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

// Item implements [workq.Notification]: the carried work, or nil when the
// wake names a registration the work has since left (its handle retired
// or registered again for a later admission).
func (n hint) Item() workq.Work {
	if g, ok := n.work.(gatedWork); ok && g.announcedBy(n.Wake) {
		return n.work
	}
	return nil
}

// gatedWork is a queued work item admitted through a permit gate: it can
// say whether a completion wake names one of its admission's demands.
type gatedWork interface {
	announcedBy(permits.Wake) bool
}

// relaying is the execution of a driver that permits registering: a
// controller's, whose relay is typed on this package's wake. The inline
// driver offers none.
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
// in flight, and above one the offers refused during it. An offer that
// finds the counter at zero wins and relays; any other offer is refused,
// which the pool handles honestly (the rank declines, its balance is
// lendable), and the attempt in flight re-checks before it lets go
// (decline). Signed so an under- or overflow is visible rather than
// wrapping into a plausible count.
type hintAttendant struct {
	attempts atomic.Int32
	relay    *rdvq.Listener[hint]
	work     workq.Work

	// owned marks the attempt in flight on the owning goroutine as the
	// counter's holder: the delivered attempt, or one that took the counter
	// itself. Owner-serialized like the handle.
	owned bool
}

// arm makes the attendant the wake target of every registered rank in hs,
// stamping it from the driving execution on the first arm. The relay and
// the item are constant for the item's queued life, so the stamp is
// written once, before the first install publishes it under a pool mutex,
// and a deliverer reading it under its own pool's mutex sees a settled
// value. A driver without a relay (the inline driver) arms nothing: the
// actively cycling driver is the attendance.
func (a *hintAttendant) arm(ex workq.Execution, hs []*heldPermit) {
	r, ok := ex.(relaying)
	if !ok {
		return
	}
	relay, work := r.Relay()
	switch {
	case a.relay == nil:
		a.relay, a.work = relay, work
	case a.relay != relay || a.work != work:
		panic("streampool: hint attendant re-armed for another queue or item")
	}
	armRegistered(hs, a)
}

// Notify implements [permits.Attendant]. Runs under the firing pool's
// mutex.
func (a *hintAttendant) Notify(n permits.Wake) bool {
	if a.attempts.Add(1) != 1 {
		// An attempt is in flight and will re-check; the offer is refused.
		// While the postponed list exists the refusal still relays a
		// valueless wake, so the queue's epoch counts the event for an
		// attempt that is not the counter's owner.
		a.relay.Notify(hint{})
		return false
	}
	if a.relay.Notify(hint{Wake: n, work: a.work}) {
		return true
	}
	// Nobody took the delivery: give the counter back unless an offer was
	// refused meanwhile, in which case the count stands for the sweep that
	// the refusal's relay announced.
	a.attempts.CompareAndSwap(1, 0)
	return false
}

// own begins an attempt: the delivered attempt already holds the counter,
// any other takes it if nobody holds it. Reports whether this attempt is
// the counter's owner; a non-owner attempts under the list's own
// serialization and touches no count.
func (a *hintAttendant) own(ex workq.Execution) bool {
	a.owned = ex.Announced() || a.attempts.CompareAndSwap(0, 1)
	return a.owned
}

// decline ends an owner's attempt that could not start and reports whether
// it must attempt again: an offer refused during the attempt filled a rank,
// and only this attempt re-presents it. One re-attempt per refused offer.
func (a *hintAttendant) decline() bool {
	if a.attempts.Add(-1) == 0 {
		a.owned = false
		return false
	}
	return true
}

// release ends an owner's gate-ready attempt that did not start (the park's
// confirm, or a hand-off that could not take the body): the next sweep
// attempts the item afresh. A refused offer relayed its own sweep.
func (a *hintAttendant) release() {
	if a.owned {
		a.owned = false
		a.attempts.Store(0)
	}
}

// reset clears the attendant with its handle; no offer can arrive (the
// demand departed) and no attempt is in flight.
func (a *hintAttendant) reset() {
	a.attempts.Store(0)
	a.relay, a.work, a.owned = nil, nil, false
}
