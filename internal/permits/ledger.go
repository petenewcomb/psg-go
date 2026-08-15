// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package permits

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/petenewcomb/streampool/internal/dll"
	"github.com/petenewcomb/streampool/internal/trace"
)

// ledger is a pool's money model under directed delivery
// (docs/plan/directed-delivery.md): every unit not in use and not in the pot
// lives in some party's reservation, deliveries fill reservations under the
// ledger mutex in service order, and a party's wake is a completion signal —
// it fires exactly once, when its reservation is whole.
//
// The mutex owns all multi-word movement: registration, delivery, drains,
// claims that miss, departure. The lock-free surface is exactly: the
// debit-first in-use counter, the gated CAS on a reservation's balance (the
// happy claim), the anchor load (the barrier gate and the release guard),
// and the waiting-claimants guard counter.
type ledger struct {
	mu sync.Mutex

	// resource holds the pot: free capacity checked in with the backing
	// HoldableResource. Reservations and in-use units are checked OUT of it;
	// ledger transfers between reservations never touch it — a release
	// reaches it only for the residue no shortfall wanted.
	resource HoldableResource

	// inUse counts running bodies' units, pool-wide. Claims debit it first
	// and refund on a miss (never-invisible: a mid-claim unit over-counts,
	// so concurrent use never exceeds capacity).
	inUse atomic.Int64

	// waitingClaimants counts parties blocked at the claim gate — the
	// release fast path's lock-avoidance guard: while one stands, every
	// release must deliver under the mutex (the front claimant is repaid by
	// the next release of anyone in the pool).
	waitingClaimants atomic.Int64

	// anchor publishes the demand queue's front-loaded boundary: the
	// head-most unsatisfied demand, or nil. It is the spill target, the
	// drain entry point, and the barrier gate — the acquisition fast path
	// stays lock-free on this one load, gated exactly when a shortfall
	// exists (a fresh arrival takes from the pot and jumps nobody when
	// every queued reservation is satisfied).
	anchor atomic.Pointer[Demand]

	// demands is the registered-admission queue in arrival order. At rest it
	// is front-loaded: a satisfied prefix, at most one partially-filled
	// entry, an empty suffix — transiently perturbed by in-subtree borrows,
	// restored by spill's front-first priority. An entry leaves exactly at
	// its claim (claim-only retirement). Guarded by mu.
	demands dll.List[*Demand]

	// claimants is the claim-gate queue, FIFO. Entries arrive carrying
	// whatever their reservations still hold — a drained registrant's
	// partial balance, or nothing at all for a returning parked body — and
	// deliveries fill the front first. Guarded by mu.
	claimants dll.List[*Claimant]

	// discountPolicy is the resource's own Discount when it implements
	// [DiscountingResource], else nil — the capability-discovery nil-field
	// test. Resolved once at NewPool; consulted only at stillness
	// (discount.go), where nil means every proven-unservable shortfall
	// waits.
	discountPolicy DiscountingResource
}

// potEmptyInvariant reports whether the pot may hold units: only when no
// shortfall stands in either queue. Callers assert it after every delivery
// (docs/plan/directed-delivery.md §Spill and the anchor).
//
// It reads queue state, so mu must be held.
func (l *ledger) unservedShortfall() bool {
	for c := l.claimants.Front(); c != nil; c = l.claimants.Next(c) {
		if c.account.shortfall(c.weight) > 0 {
			return true
		}
	}
	for d := l.demands.Front(); d != nil; d = l.demands.Next(d) {
		if d.account.shortfall(d.w) > 0 {
			return true
		}
	}
	return false
}

// refreshAnchor republishes the head-most unsatisfied demand (or nil). mu
// must be held; every structural or balance change to the demand queue ends
// by re-deriving it.
func (l *ledger) refreshAnchor() {
	for d := l.demands.Front(); d != nil; d = l.demands.Next(d) {
		if d.account.shortfall(d.w) > 0 {
			l.anchor.Store(d)
			return
		}
	}
	l.anchor.Store(nil)
}

// deliver places n released (or newly raised) units into reservations in
// service order — claimant queue front to tail, then demand queue front to
// tail — spilling past satisfied entries into successive shortfalls, and
// returns the residue for the pot. A reservation completed by delivery gets
// its party's one completion wake: the claimant's direct waiter, or the
// demand's attendant. mu must be held.
func (l *ledger) deliver(n uint64) (residue uint64) {
	for c := l.claimants.Front(); n > 0 && c != nil; c = l.claimants.Next(c) {
		n = l.fill(c.account, c.weight, n, func() { c.waiter.Notify() })
	}
	for d := l.demands.Front(); n > 0 && d != nil; d = l.demands.Next(d) {
		n = l.fill(d.account, d.w, n, func() {
			if a := d.attendant; a != nil {
				a.Notify()
			} else if trace.IsEnabled() {
				trace.Logf(context.Background(), "permits.fill", "ledger=%p Demand=%p completed UNATTENDED", l, d)
			}
		})
	}
	l.refreshAnchor()
	return n
}

// fill moves up to n units into the account's reservation toward weight and
// returns what remains; when the fill completes the reservation it fires
// wake — the party's single completion signal. mu must be held.
//
//nolint:contextcheck // background context used only for tracing
func (l *ledger) fill(a *Account, weight, n uint64, wake func()) uint64 {
	short := a.shortfall(weight)
	if short == 0 {
		return n
	}
	take := min(short, n)
	a.reserved.Add(take)
	if take == short {
		if trace.IsEnabled() {
			trace.Logf(context.Background(), "permits.fill", "ledger=%p Account=%p completed w=%d", l, a, weight)
		}
		wake()
	}
	return n - take
}

// release returns a running body's w units to the pool: the in-use debit
// comes off, and the units flow by the delivery order.
func (l *ledger) release(w uint64) {
	l.inUse.Add(-int64(w)) //nolint:gosec // G115: w came from a validated int weight
	l.releaseUnits(w)
}

// releaseReserved returns a private, never-claimed reservation to the pool —
// the freed-without-executing path. Same flow as release without the in-use
// debit (the units never converted).
func (l *ledger) releaseReserved(w uint64) {
	l.releaseUnits(w)
}

// releaseUnits flows w returning units by the delivery order. The fast path
// stays lock-free behind the guards: with no anchor and no waiting
// claimants, the units go straight home to the pot; the post-release anchor
// re-check closes the racing-registrant window (a registration that lost the
// race re-derives capacity from the pot in its own mutex sweep).
//
//nolint:contextcheck // background context used only for tracing
func (l *ledger) releaseUnits(w uint64) {
	if trace.IsEnabled() {
		trace.Logf(context.Background(), "permits.release", "ledger=%p w=%d guarded=%v", l, w, l.guarded())
	}
	if !l.guarded() {
		l.resource.Release(int(w)) //nolint:gosec // G115: bounded by a validated int weight
		if l.guarded() {
			// A shortfall registered between the guard loads and the pot
			// deposit: sweep the pot back through delivery so the deposit
			// cannot strand. Paired with the registering side's own
			// mutex-held sweep, one of the two always observes the other —
			// deposit-then-load here, register-then-sweep there.
			l.mu.Lock()
			l.sweepPot()
			s, ok := l.stillness()
			l.mu.Unlock()
			l.consult(s, ok)
		}
		return
	}
	l.mu.Lock()
	if residue := l.deliver(w); residue > 0 {
		l.resource.Release(int(residue)) //nolint:gosec // G115: residue ≤ w
	}
	s, ok := l.stillness()
	l.mu.Unlock()
	l.consult(s, ok)
}

// guarded reports whether a release may bypass delivery: only when no party
// anywhere could be owed the units — no anchored demand shortfall, no
// claimant blocked at the gate.
func (l *ledger) guarded() bool {
	return l.anchor.Load() != nil || l.waitingClaimants.Load() != 0
}

// sweepPot draws whatever the pot can supply toward the outstanding
// shortfalls and delivers it — the registration-side arm that closes the
// draw/register race (docs/plan/directed-delivery.md §The Resource
// taxonomy), and the release-side compensation's shared body. mu must be
// held.
func (l *ledger) sweepPot() {
	need := l.totalShortfall()
	if need == 0 {
		return
	}
	got := l.resource.TryAcquireUpTo(int(need)) //nolint:gosec // G115: shortfall bounded by registered weights
	if got == 0 {
		return
	}
	if residue := l.deliver(uint64(got)); residue > 0 { //nolint:gosec // G115: got is a 0..need draw
		l.resource.Release(int(residue)) //nolint:gosec // G115: residue ≤ got
	}
}

// totalShortfall sums both queues' unfilled amounts. mu must be held.
func (l *ledger) totalShortfall() (sum uint64) {
	for c := l.claimants.Front(); c != nil; c = l.claimants.Next(c) {
		sum += c.account.shortfall(c.weight)
	}
	for d := l.demands.Front(); d != nil; d = l.demands.Next(d) {
		sum += d.account.shortfall(d.w)
	}
	return
}

// recallToFront runs the drain discipline for the beneficiary with nothing
// ahead of it — the front claimant's recall
// (docs/plan/directed-delivery.md §The drain discipline). Sources behind the
// beneficiary drain freely, deepest-first: demands' reservations tail-first,
// then junior claimants' reservations tail-first. Units behind the front
// cannot advance their own holders until the front completes — deliveries
// serve the front first — so moving them forward costs their holders
// nothing in service order and accelerates the completion the whole queue
// waits on. There are no exclusions and no pairwise debt: the drained
// holders keep their queue positions and are made whole by delivery order.
//
// It runs, mu held, at every point the pool's parked money changes shape
// with a front claimant standing: a party registered (its carried residue
// became drainable), the front advanced, a departure re-homed units. This
// is the liveness backstop the completion-signal model rests on — without
// it, capacity fragmented across partial reservations of parked parties
// deadlocks with nothing in use and nothing owed a wake.
//
//nolint:contextcheck // background context used only for tracing
func (l *ledger) recallToFront() {
	front := l.claimants.Front()
	if front == nil {
		return
	}
	need := front.account.shortfall(front.weight)
	if need == 0 {
		return
	}
	for d := l.demands.Back(); need > 0 && d != nil; d = l.demands.Prev(d) {
		need -= l.drain(d.account, front.account, need)
	}
	for c := l.claimants.Back(); need > 0 && c != nil && c != front; c = l.claimants.Prev(c) {
		need -= l.drain(c.account, front.account, need)
	}
	if trace.IsEnabled() {
		trace.Logf(context.Background(), "permits.recallToFront",
			"ledger=%p Claimant=%p w=%d still-short=%d", l, front, front.weight, need)
	}
	if need == 0 {
		front.waiter.Notify()
	}
	l.refreshAnchor()
}

// conservationProbe is TEMPORARY wedge-4 diagnostic instrumentation (see
// WORKING_NOTES): at a mutex-section tail it compares the resource's
// checked-out count against the pool-side accounted sum Σ reserved + in-use.
// The difference (slack) is legitimately positive while private draws are
// outstanding — handles hold them outside the pool's view — and transiently
// negative under another party's debit-first claim; at a rest state with all
// workers idle it must be zero, so a persistent nonzero residue is a
// conservation leak and its first divergence names the leaking path. mu must
// be held.
//
//nolint:contextcheck // background context used only for tracing
func (l *ledger) conservationProbe() {
	if !trace.IsEnabled() {
		return
	}
	cr, ok := l.resource.(interface{ CheckedOut() int })
	if !ok {
		return
	}
	var reserved uint64
	for c := l.claimants.Front(); c != nil; c = l.claimants.Next(c) {
		reserved += c.account.reserved.Load()
	}
	for d := l.demands.Front(); d != nil; d = l.demands.Next(d) {
		reserved += d.account.reserved.Load()
	}
	inUse := l.inUse.Load()
	out := cr.CheckedOut()
	//nolint:gosec // G115: diagnostic arithmetic only
	slack := int64(out) - int64(reserved) - inUse
	trace.Logf(context.Background(), "permits.conserve",
		"ledger=%p checkedOut=%d reserved=%d inUse=%d slack=%d", l, out, reserved, inUse, slack)
}

// fund fills d's standing reservation by draining the pool's queued
// sources, in the drain discipline's order for a demand beneficiary:
// junior demands deepest-first drain freely, and only for the remainder
// the last-resort classes — senior demands and then claimants,
// deepest-first so the front is touched last. A reservation completed here
// fires the demand's attendant — the party's one completion signal. mu
// must be held.
//
//nolint:contextcheck // background context used only for tracing
func (l *ledger) fund(d *Demand) {
	a := d.account
	if a == nil || !l.demands.Owns(d) {
		panic("permits: fund of an unregistered demand")
	}
	need := a.shortfall(d.w)
	if need == 0 {
		return
	}

	// Pass 1 — juniors, deepest-first: sources behind the beneficiary lose
	// nothing in service order (deliveries serve the front first), so
	// moving their units forward is free.
	for dm := l.demands.Back(); need > 0 && dm != nil && dm != d; dm = l.demands.Prev(dm) {
		need -= l.drain(dm.account, a, need)
	}

	// Pass 2 — last resort, nearest the front last: senior demands, then
	// claimants. Draining a senior delays it for a junior's benefit;
	// liveness may require it, so it is ordered, not forbidden — the
	// drained holders keep their queue positions and delivery order makes
	// them whole.
	for dm := l.demands.Prev(d); need > 0 && dm != nil; dm = l.demands.Prev(dm) {
		need -= l.drain(dm.account, a, need)
	}
	for c := l.claimants.Back(); need > 0 && c != nil; c = l.claimants.Prev(c) {
		need -= l.drain(c.account, a, need)
	}

	if trace.IsEnabled() {
		trace.Logf(context.Background(), "permits.fund",
			"ledger=%p Demand=%p w=%d reserved=%d attended=%v", l, d, d.w, a.reserved.Load(), d.attendant != nil)
	}
	if a.shortfall(d.w) == 0 {
		if att := d.attendant; att != nil {
			att.Notify()
		}
	}
	l.recallToFront()
	l.refreshAnchor()
}

// distribute pushes a registering party's carried balance to the pool's
// standing shortfalls, in the same service order a release's delivery uses
// — claimants front to tail, then demands front to tail — stopping when
// the units or the shortfalls run out. Registration is an idling
// transition, so the push runs in the registration's own mutex section: a
// junior holding units while seniors stand short is the front-loaded
// shape's violation, repaired at the moment it would arise (a converted
// below-prefix entry surrenders its whole balance the same way,
// docs/plan/pot-at-park.md §Postpone). until bounds the demand sweep at
// the distributor's own queue position — exactly self-exclusion. The
// remainder stays home in the reservation: this is a ledger transfer, not
// a release, so the pot is never touched, and the distributor keeps its
// queue position with delivery order owing it repair. A reservation
// completed here gets its party's one completion wake, exactly as
// delivery's fill fires it. mu must be held.
func (l *ledger) distribute(from *Account, until *Demand) {
	avail := from.reserved.Load()
	if avail == 0 {
		return
	}
	for c := l.claimants.Front(); avail > 0 && c != nil; c = l.claimants.Next(c) {
		avail -= l.give(from, c.account, c.weight, avail, func() { c.waiter.Notify() })
	}
	for dm := l.demands.Front(); avail > 0 && dm != nil && dm != until; dm = l.demands.Next(dm) {
		avail -= l.give(from, dm.account, dm.w, avail, func() {
			if a := dm.attendant; a != nil {
				a.Notify()
			}
		})
	}
	l.refreshAnchor()
}

// sweepOverage makes a postponing attempt's overage — a satisfied
// standing balance at a rank above the attempt's miss — eagerly
// reachable: it runs the pool's evaluation at the boundary, so the drain
// discipline (the front claimant's recall, the stillness fund) moves the
// balance wherever the service order owes it without waiting for the
// next unrelated section (docs/plan/pot-at-park.md §Postpone). The
// discipline is the only mover: a hand-rolled donation walk here would
// invert the front-loaded order for the sweeper's juniors and the same
// section's fund would reverse it — a paid round trip firing two
// completion wakes for zero net movement.
func (l *ledger) sweepOverage(d *Demand) {
	l.mu.Lock()
	if !l.demands.Owns(d) || d.account.privatized {
		l.mu.Unlock()
		return
	}
	l.recallToFront()
	l.refreshAnchor()
	s, ok := l.stillness()
	l.mu.Unlock()
	l.consult(s, ok)
}

// give moves up to avail units from a distributor's reservation toward a
// recipient's weight — distribution's fill, firing wake when it completes
// the recipient's reservation. mu must be held.
func (l *ledger) give(from, to *Account, weight, avail uint64, wake func()) uint64 {
	short := to.shortfall(weight)
	if short == 0 {
		return 0
	}
	take := l.drain(from, to, min(short, avail))
	if take == short {
		wake()
	}
	return take
}

// drain moves up to need units from one reservation to another — the
// ledger transfer at the heart of distribution and recall. The drained
// holder keeps its queue position and is made whole by delivery order; no
// receivable exists, because permits are fungible and every holder of idle
// units is queued (docs/plan/pot-at-park.md §The invariant). A privatized
// reservation yields nothing: its balance is in its holder's
// attempt-scoped custody, outside the money model exactly as an in-use
// unit is. mu must be held.
func (l *ledger) drain(from, to *Account, need uint64) uint64 {
	if from.privatized {
		return 0
	}
	take := min(from.reserved.Load(), need)
	if take > 0 {
		from.reserved.Add(-take)
		to.reserved.Add(take)
	}
	return take
}
