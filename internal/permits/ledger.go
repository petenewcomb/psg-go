// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package permits

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/petenewcomb/streampool/internal/dll"
	"github.com/petenewcomb/streampool/internal/rdvq"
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
	// epoch counts new capacity at this pool: a release, a capacity
	// raise, a departing holder's units. A decline at this pool
	// ([Demand.declinedAt]) stands while it is unchanged.
	epoch atomic.Uint64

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

	// waitingClaimants counts parties blocked at the claim gate, short or
	// whole. No path reads it as a guard: a short claimant is published in
	// the sentinel before its registration sweeps the pot, and a whole one
	// waiting to finish is owed nothing.
	waitingClaimants atomic.Int64

	// borrowable counts units checked out of the resource and held by the
	// framework for the waiting parties (docs/plan/borrowable-capital.md):
	// the cover of the offered prefix, and capital toward the first
	// uncovered party. Fed lock-free by every release made while an
	// uncovered party stands; drawn lock-free by a returning parked body
	// (claimParked), and under mu by an offered party's claim, a claimant's
	// finish, a delivery, and the walk at stillness. What it holds beyond
	// the waiting parties' needs is surplus, which a section's tail returns
	// to the pot (publish).
	borrowable atomic.Int64

	// sentinel publishes the threshold: the borrowable level at which the
	// first uncovered party would be covered — the covered parties'
	// outstanding needs plus that party's — or zero when no uncovered party
	// stands. A negative value is the threshold negated: a release has
	// claimed the crossing and its section is on the way. Until that
	// section's tail publishes, no other section replaces the mark: their
	// walks serve whatever the capital covers, releases only deposit, and
	// no second release enters for work a running section already does.
	// Written under mu (publishThreshold) except for that claim; read
	// lock-free by the release loop and the arrival gate, which only a
	// positive threshold shuts.
	sentinel atomic.Int64

	// saturated publishes whether more than one party stands uncovered
	// with its owner present: short, with no cover set aside for it,
	// claimants included. A covered party is served and waits only for its
	// own claim; a second-tier party (owner absent, or declined) waits for
	// its owner, not for the pool, so it is not the pool's backlog (PN
	// 2026-12-04: a pump-to-be parked at a gate on this pool would
	// otherwise wait on its own absent items). Written under mu at every
	// section's tail (refreshAnchor); read lock-free by Regulators, for
	// which a saturated pool holds back the intake that feeds it
	// (WORKING_NOTES "LIMITER GROUNDING INTERFACE", PN 2026-12-03).
	saturated atomic.Bool
	// saturationWaiters are the parties waiting for saturated to clear. The
	// tail that clears it wakes one; each woken party passes the wake on
	// while the pool stays unsaturated (release by chain).
	saturationWaiters rdvq.Waiters[Wake]

	// boundary is the last party, in service order, that the latest walk
	// left offered and covered; nil for none. The offered parties are
	// exactly a prefix of the service order, so this one pointer says who
	// they are: a party is offered now when it stands at or before the
	// boundary and carries the hint of its wake. Cover lost to a claimant
	// moves the boundary back in one store, and cover regained is offered
	// afresh to whoever stands past it; nothing is swept. It steps back
	// when the party it names leaves the queue or declines (retreat).
	// Guarded by mu.
	boundary any

	// entering is set by the release that won a crossing, for the length of
	// its section: only that section's tail replaces the negated threshold.
	// Guarded by mu.
	entering bool

	// floor publishes the covered parties' outstanding needs: the part of
	// borrowable that is spoken for. A lock-free draw that leaves
	// borrowable below it has taken an offered party's cover and runs a
	// section, so that party is covered and offered afresh. Written under
	// mu with the sentinel.
	floor atomic.Int64

	// head is the front party — the first party standing short in service
	// order, claimant or demand — whose allowance overtake counts. A change
	// of party, not of its need, resets overtake; the party is its account,
	// which a demand's claim carries into the claimant it becomes. Guarded
	// by mu.
	head any

	// overtake counts the units that may still be released past the front
	// party before the walk must deliver to it: the resource's checked-out
	// units less the party's weight when it reached the front — one
	// turnover of the units that may be out beside its share — decremented
	// by every unit a release deposits. Above zero the front party is
	// barged: it is offered its cover and claims it for itself. At or below
	// zero the walk delivers its cover into its reservation
	// (docs/plan/borrowable-capital.md, the bound). Reset under mu; the
	// decrement is lock-free, so a release racing the reset counts against
	// whichever party it lands on — an error of one release.
	overtake atomic.Int64

	// anchor publishes the demand queue's front-loaded boundary: the
	// head-most unsatisfied demand, or nil. It is the spill target, the
	// drain entry point, and the barrier gate — the acquisition fast path
	// stays lock-free on this one load, gated exactly when a shortfall
	// exists (a fresh arrival takes from the pot and jumps nobody when
	// every queued reservation is satisfied).
	anchor atomic.Pointer[Demand]

	// demands is the registered-admission queue: unstamped demands stand in
	// arrival order, stamped ones in stamp order across the slots their
	// arrivals created (see place). At rest it is front-loaded: a satisfied
	// prefix, at most one partially-filled entry, an empty suffix —
	// transiently perturbed by in-subtree borrows, restored by spill's
	// front-first priority. An entry leaves exactly at its claim (claim-only
	// retirement). Guarded by mu.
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

// newWake mints the conserved value every completion wake this ledger fires
// carries ([rdvq.Notification]): the wake's consumer settles it by outcome,
// and a forward comes back through ForwardWake.
func (l *ledger) newWake() Wake {
	return Wake{l: l}
}

// ForwardWake is the forward of a claimant wake ([Wake] naming this ledger
// only): the holder could not act on it, so the pool re-proves under its own
// lock what its capital should do. Runs with no lock held; idempotent at
// rest, so late and duplicate forwards are no-ops. It touches no demand's
// outstanding wake — that obligation belongs to the completion wake's holder
// ([Wake.Forward], or the claim) — and an evaluation resumed while one
// stands simply defers again.
//
//nolint:contextcheck // background context used only for tracing
func (l *ledger) ForwardWake() {
	if trace.IsEnabled() {
		trace.Logf(context.Background(), "permits.forward", "ledger=%p", l)
	}
	l.mu.Lock()
	s, ok := l.stillness(nil)
	l.mu.Unlock()
	l.consult(s, ok)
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

// frontShortfall returns the head-most demand standing short — the next
// beneficiary of the delivery order, and the fund's. mu must be held.
func (l *ledger) frontShortfall() *Demand {
	for d := l.demands.Front(); d != nil; d = l.demands.Next(d) {
		if d.account.shortfall(d.w) > 0 {
			return d
		}
	}
	return nil
}

// nextShortfall returns the first unsatisfied demand after d in queue order,
// or nil. mu must be held.
func (l *ledger) nextShortfall(d *Demand) *Demand {
	for d = l.demands.Next(d); d != nil; d = l.demands.Next(d) {
		if d.account.shortfall(d.w) > 0 {
			return d
		}
	}
	return nil
}

// refreshAnchor republishes the head-most unsatisfied demand (or nil), the
// front party with its allowance, and the threshold, from the queues as
// they stand. mu must be held; every structural or balance change to either
// queue ends by re-deriving them.
func (l *ledger) refreshAnchor() {
	var anchor *Demand
	for d := l.demands.Front(); d != nil; d = l.demands.Next(d) {
		if d.account.shortfall(d.w) > 0 {
			anchor = d
			break
		}
	}
	l.anchor.Store(anchor)

	var head any
	var weight uint64
	l.eachShort(func(c *Claimant, d *Demand, _ uint64) bool {
		if c != nil {
			head, weight = c, c.weight
		} else {
			head, weight = d, d.w
		}
		return false
	})
	threshold, floor, saturated := l.measure()
	l.publishThreshold(threshold, floor)
	l.publishSaturated(saturated)
	if partyAccount(head) != partyAccount(l.head) {
		var overtake int64
		if head != nil {
			overtake = int64(l.resource.CheckedOut()) - int64(weight) //nolint:gosec // G115: a registered weight
		}
		l.overtake.Store(overtake)
	}
	l.head = head
}

// publishSaturated stores the saturation flag; the store that clears it
// wakes one waiter (release by chain). mu must be held.
func (l *ledger) publishSaturated(saturated bool) {
	if l.saturated.Swap(saturated) && !saturated {
		l.saturationWaiters.Notify(Wake{})
	}
}

// publishThreshold stores the floor and, unless a release's mark stands
// that this section does not own, the threshold. A standing mark is
// non-zero, so a registering party is published by it all the same. mu
// must be held.
func (l *ledger) publishThreshold(threshold, floor int64) {
	l.floor.Store(floor)
	if l.entering || l.sentinel.Load() >= 0 {
		l.sentinel.Store(threshold)
	}
}

// reserve is the capital a party behind the front may not be offered: the
// front party's remaining allowance — the units bargers, who outrank every
// demand, may still take before the front must be served
// (docs/plan/borrowable-capital.md, the reserve). It shrinks with every
// deposit and is gone when the front is handed its cover.
func (l *ledger) reserve() int64 {
	if o := l.overtake.Load(); o > 0 {
		return o
	}
	return 0
}

// reached reports whether borrowable b reaches threshold t. With no party
// covered (floor zero) the threshold is the front party's need, which any
// capital covers; past the front the reserve is held back.
func (l *ledger) reached(t, floor, b int64) bool {
	if floor > 0 {
		b -= l.reserve()
	}
	return t > 0 && b >= t
}

// measure computes the threshold and the floor from the queues, borrowable,
// and the boundary as they stand, without serving anyone: the covered
// parties' outstanding needs, and those plus the first uncovered party's.
// The front party and a party offered now are covered by any capital; any
// other party only by capital beyond the reserve. saturated reports a
// second uncovered party whose owner is present: the covered parties are a
// prefix of the service order, so every short party after the first
// uncovered one is uncovered too, and the present parties (claimants, then
// present demands) come before the second-tier ones, so the walk stops at
// the second present one or at the first second-tier one. mu must be held.
func (l *ledger) measure() (threshold, floor int64, saturated bool) {
	b, reserve := l.borrowable.Load(), l.reserve()
	first, beyond := true, l.boundary == nil
	uncovered, presentUncovered := false, 0
	present := func(c *Claimant, d *Demand) bool { return c != nil || !d.secondTier(l) }
	l.eachParty(func(c *Claimant, d *Demand, short uint64) bool {
		if uncovered {
			if !present(c, d) {
				return false // second tier from here on
			}
			if short > 0 {
				presentUncovered++
			}
			saturated = presentUncovered > 1
			return !saturated
		}
		offered := !beyond && hinted(c, d)
		if samePart(l.boundary, c, d) {
			beyond = true
		}
		if short == 0 {
			return true
		}
		need := int64(short) //nolint:gosec // G115: a registered weight
		avail := b
		if !first && !offered {
			avail -= reserve
		}
		first = false
		if floor+need > avail {
			threshold = floor + need
			uncovered = true
			if !present(c, d) {
				return false // no present party after a second-tier one
			}
			presentUncovered = 1
			return true
		}
		floor += need
		return true
	})
	return threshold, floor, saturated
}

// hinted reports whether the party carries the hint of an offer's wake.
func hinted(c *Claimant, d *Demand) bool {
	if c != nil {
		return c.offered
	}
	return d.offered.Load()
}

// samePart reports whether party is the claimant or demand given.
func samePart(party any, c *Claimant, d *Demand) bool {
	if c != nil {
		return party == any(c)
	}
	return party == any(d)
}

// within reports whether d stands at or before the boundary: the authority
// for an offered demand's draw, since the hint it carries is never swept
// and may outlive its cover. mu must be held.
func (l *ledger) within(d *Demand) bool {
	if l.boundary == nil || d.secondTier(l) {
		return false
	}
	found := false
	l.eachParty(func(c *Claimant, e *Demand, _ uint64) bool {
		if e == d {
			found = true
			return false
		}
		return !samePart(l.boundary, c, e)
	})
	return found
}

// retreat steps the boundary back when the party it names is about to
// leave the queue or to decline: to the party before it in service order,
// which marks the same position whatever its own state. mu must be held,
// the party still linked.
func (l *ledger) retreat(party any) {
	if party == nil || l.boundary != party {
		return
	}
	l.boundary = nil
	switch p := party.(type) {
	case *Claimant:
		if prev := l.claimants.Prev(p); prev != nil {
			l.boundary = prev
		}
	case *Demand:
		for e := l.demands.Prev(p); e != nil; e = l.demands.Prev(e) {
			if !e.secondTier(l) {
				l.boundary = e
				return
			}
		}
		if last := l.claimants.Back(); last != nil {
			l.boundary = last
		}
	}
}

// eachParty visits every party in service order — claimants front to tail,
// presented demands in seat order, then second-tier demands in seat order,
// as deliver orders them — with its shortfall, until visit returns false. mu
// must be held.
func (l *ledger) eachParty(visit func(c *Claimant, d *Demand, short uint64) bool) {
	for c := l.claimants.Front(); c != nil; c = l.claimants.Next(c) {
		if !visit(c, nil, c.account.shortfall(c.weight)) {
			return
		}
	}
	second := false
	for d := l.demands.Front(); d != nil; d = l.demands.Next(d) {
		if d.secondTier(l) {
			second = true
			continue
		}
		if !visit(nil, d, d.account.shortfall(d.w)) {
			return
		}
	}
	if !second {
		return
	}
	for d := l.demands.Front(); d != nil; d = l.demands.Next(d) {
		if d.secondTier(l) && !visit(nil, d, d.account.shortfall(d.w)) {
			return
		}
	}
}

// eachShort is eachParty over the parties standing short.
func (l *ledger) eachShort(visit func(c *Claimant, d *Demand, short uint64) bool) {
	l.eachParty(func(c *Claimant, d *Demand, short uint64) bool {
		return short == 0 || visit(c, d, short)
	})
}

// partyAccount is the account behind a party, or nil for none.
func partyAccount(party any) *Account {
	switch p := party.(type) {
	case *Claimant:
		return p.account
	case *Demand:
		return p.account
	}
	return nil
}

// deliver places n released (or newly raised) units into reservations in
// service order — claimant queue front to tail, then demand queue front to
// tail — spilling past satisfied entries into successive shortfalls, and
// returns the residue for the pot. A reservation completed by delivery gets
// its party's one completion wake: the claimant's direct waiter, or the
// demand's attendant (see notifyCompletion for self). mu must be held.
func (l *ledger) deliver(n uint64, self *Demand) (residue uint64) {
	for c := l.claimants.Front(); n > 0 && c != nil; c = l.claimants.Next(c) {
		n = l.fill(c.account, c.weight, n, func() { c.waiter.Notify(l.newWake()) })
	}
	// Presented demands first in seat order, then second-tier ones in
	// seat order: a second-tier party is fed only when nobody present is
	// short, so capital parks at second-tier holders at quiet instead of
	// cycling through them under load. No unit rests in the pot while any
	// shortfall stands, second tier included.
	for d := l.demands.Front(); n > 0 && d != nil; d = l.demands.Next(d) {
		if d != self && d.secondTier(l) {
			continue
		}
		n = l.fill(d.account, d.w, n, func() { l.notifyCompletion(d, self) })
	}
	for d := l.demands.Front(); n > 0 && d != nil; d = l.demands.Next(d) {
		if d == self || !d.secondTier(l) {
			continue
		}
		n = l.fill(d.account, d.w, n, func() { l.notifyCompletion(d, self) })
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

// publish is every mutex section's tail for the borrowable count
// (docs/plan/borrowable-capital.md, prefix offers): it serves the covered
// prefix, publishes the threshold and the floor, and returns surplus to the
// pot when no uncovered party stands. The values are stored before
// borrowable is read again: a release deposits and then re-reads the
// sentinel, and a lock-free draw re-reads the floor after it draws, so a
// crossing or a broken cover made during the section is seen here or by
// its maker. self is the demand whose owner is the evaluating goroutine
// (notifyCompletion). mu must be held.
func (l *ledger) publish(self *Demand) {
	for {
		threshold, floor, delivered, ok := l.serve(self)
		if delivered {
			l.refreshAnchor() // the front party may have changed, and its allowance with it
		}
		if !ok {
			// A lock-free draw took a delivery's units, or the front party
			// was handed its cover: walk again, by the new front's reserve.
			continue
		}
		l.publishThreshold(threshold, floor)
		if trace.IsEnabled() {
			trace.Logf(context.Background(), "permits.publish", "ledger=%p threshold=%d floor=%d borrowable=%d overtake=%d",
				l, threshold, floor, l.borrowable.Load(), l.overtake.Load())
		}
		b := l.borrowable.Load()
		if l.reached(threshold, floor, b) || b < floor {
			continue
		}
		if threshold == 0 && b > floor {
			// Nobody waiting needs it: free capacity, for arrivals.
			if !l.borrowable.CompareAndSwap(b, floor) {
				continue
			}
			l.resource.Release(int(b - floor))
		}
		// The walk may have covered parties without a delivery, which
		// refreshAnchor did not see: publish saturation from the queues as
		// the walk left them.
		_, _, saturated := l.measure()
		l.publishSaturated(saturated)
		return
	}
}

// serve walks the parties in service order with a running total against
// borrowable, and serves each one standing short that the total covers. A
// party is offered its cover — woken to claim it for itself, the cover
// resting in borrowable where a returning parked body may still take it;
// past the front party only capital beyond the reserve counts, so that
// queued demands do not take what bargers are still entitled to — unless
// the cover must be placed in its reservation: the front party whose
// allowance is spent, a party whose offer does not land, a second-tier party
// (declined, or its owner known absent: placed, never offered), and the
// evaluating goroutine's own demand (its re-check reads the result). A
// covered party is woken when it stands past the boundary — never offered,
// or offered cover it has since lost — or carries no hint, having joined
// inside the offered prefix. The walk stops at the first party the total
// does not cover: nobody behind an uncovered party is served, and the
// boundary comes to rest on the last party left offered. It reports the
// threshold and the floor it served by, whether it delivered, and false
// when the walk must run again: a delivery lost its draw to a concurrent
// lock-free draw, or the front party was handed its cover, so the party
// behind it is the front now, with a fresh allowance the rest of this pass
// did not reckon with. mu must be held.
func (l *ledger) serve(self *Demand) (threshold, floor int64, delivered, ok bool) {
	b, reserve := l.borrowable.Load(), l.reserve()
	ok = true
	first, beyond := true, l.boundary == nil
	var last any
	l.eachParty(func(c *Claimant, d *Demand, short uint64) bool {
		offered := !beyond && hinted(c, d)
		if samePart(l.boundary, c, d) {
			beyond = true
		}
		if short == 0 {
			return true
		}
		need := int64(short) //nolint:gosec // G115: a registered weight
		front := first
		first = false
		avail := b
		if !front && !offered {
			avail -= reserve // held back for bargers until the front is served
		}
		if floor+need > avail {
			threshold = floor + need
			return false
		}
		place := false
		switch {
		case front && l.overtake.Load() <= 0:
			place = true
		case c != nil:
			if !offered {
				// A claimant not parked looks for itself when it parks.
				c.waiter.Notify(l.newWake())
				c.offered = true
			}
		case d == self || d.secondTier(l):
			place = true
		case !offered:
			att := d.attendant
			d.offered.Store(true) // before the wake: the woken party looks at once
			if att == nil || !att.Notify(Wake{d: d, gen: d.gen.Load(), offer: true}) {
				place = true
			}
		}
		if !place {
			floor += need
			if c != nil {
				last = c
			} else {
				last = d
			}
			return true
		}
		if !l.borrowable.CompareAndSwap(b, b-need) {
			ok = false
			return false
		}
		b -= need
		delivered = true
		if c != nil {
			c.offered = false
			l.fill(c.account, c.weight, short, func() { c.waiter.Notify(l.newWake()) })
		} else {
			d.offered.Store(false)
			l.fill(d.account, d.w, short, func() { l.notifyCompletion(d, self) })
		}
		if front {
			ok = false
			return false
		}
		return true
	})
	if ok {
		l.boundary = last
	}
	return threshold, floor, delivered, ok
}

// takeBorrowable draws n units from borrowable when it holds them, with
// one CAS and no lock — the draw of every party that may take the capital
// the workload holds: a returning parked body, a claimant at its claim, a
// woken head (docs/plan/borrowable-capital.md).
func (l *ledger) takeBorrowable(n uint64) bool {
	for {
		b := uint64(l.borrowable.Load()) //nolint:gosec // G115: borrowable is never negative
		if b < n {
			return false
		}
		if l.borrowable.CompareAndSwap(int64(b), int64(b-n)) { //nolint:gosec // G115: n ≤ b
			return true
		}
	}
}

// drawBorrowable moves short units from borrowable into a's reservation
// when borrowable holds them. mu must be held.
func (l *ledger) drawBorrowable(a *Account, short uint64) bool {
	if !l.takeBorrowable(short) {
		return false
	}
	a.reserved.Add(short)
	return true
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

// releaseUnits flows w returning units (docs/plan/borrowable-capital.md,
// the release and prefix offers), lock-free unless they bring borrowable to
// the threshold. With no uncovered party the units go home to the pot, and
// the re-read of the sentinel after the deposit closes the race with a
// party that published meanwhile (publish-then-sweep on its side): the
// release draws back from the pot what it put there — one atomic draw at
// the resource — and goes around, or finds the units taken and is done.
// With an uncovered party standing the units join borrowable, and the
// release re-reads the sentinel after its deposit: the one release that
// finds borrowable at the threshold and wins the CAS that negates it enters
// the mutex, where the section's walk serves everyone the capital covers;
// every other release returns.
//
//nolint:contextcheck // background context used only for tracing
func (l *ledger) releaseUnits(w uint64) {
	l.epoch.Add(1)
	if trace.IsEnabled() {
		trace.Logf(context.Background(), "permits.release", "ledger=%p w=%d sentinel=%d", l, w, l.sentinel.Load())
	}
	have := int64(w) //nolint:gosec // G115: w came from a validated int weight
	deposited := false
	for {
		t := l.sentinel.Load()
		if t == 0 {
			if have == 0 {
				return
			}
			l.resource.Release(int(have))
			if l.sentinel.Load() == 0 {
				return
			}
			// A short party published between the sentinel load and the pot
			// deposit, and its sweep may have run before the deposit, which
			// must not strand. Units already gone went to a party entitled
			// to the pot — that sweep, another release's draw-back.
			have = int64(l.resource.TryAcquireUpTo(int(have)))
			continue
		}
		if have > 0 {
			l.borrowable.Add(have)
			l.overtake.Add(-have)
			have, deposited = 0, true
			continue // re-read the sentinel after the deposit
		}
		enter := false
		switch {
		case t < 0:
			// A section is answering a crossing; it reads borrowable again
			// after it publishes, so the deposit is seen.
		case l.reached(t, l.floor.Load(), l.borrowable.Load()):
			if !l.sentinel.CompareAndSwap(t, -t) {
				continue
			}
			enter = true
		}
		// A deposit that idles the pool — nothing in use, a party still
		// uncovered — is the premises-true transition the stillness proof
		// judges (a party no capacity can ever cover is refused there).
		if enter || (deposited && l.inUse.Load() == 0) {
			l.mu.Lock()
			l.entering = enter
			s, ok := l.stillness(nil)
			l.entering = false
			l.mu.Unlock()
			l.consult(s, ok)
		}
		return
	}
}

// sweepPot draws whatever the pot can supply toward the outstanding
// shortfalls and delivers it — the registration-side arm that closes the
// draw/register race (docs/plan/directed-delivery.md §The Resource
// taxonomy), run after the registering party is published, and a capacity
// raise's delivery. mu must be held.
func (l *ledger) sweepPot(self *Demand) {
	need := l.totalShortfall()
	if need == 0 {
		return
	}
	got := l.resource.TryAcquireUpTo(int(need)) //nolint:gosec // G115: shortfall bounded by registered weights
	if got == 0 {
		return
	}
	if residue := l.deliver(uint64(got), self); residue > 0 { //nolint:gosec // G115: got is a 0..need draw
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
		front.waiter.Notify(l.newWake())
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
	var reserved uint64
	for c := l.claimants.Front(); c != nil; c = l.claimants.Next(c) {
		reserved += c.account.reserved.Load()
	}
	for d := l.demands.Front(); d != nil; d = l.demands.Next(d) {
		reserved += d.account.reserved.Load()
	}
	inUse := l.inUse.Load()
	borrowable := l.borrowable.Load()
	out := l.resource.CheckedOut()
	//nolint:gosec // G115: diagnostic arithmetic only
	slack := int64(out) - int64(reserved) - inUse - borrowable
	if trace.IsEnabled() {
		trace.Logf(context.Background(), "permits.conserve",
			"ledger=%p checkedOut=%d reserved=%d inUse=%d borrowable=%d slack=%d", l, out, reserved, inUse, borrowable, slack)
	}
}

// fundWalk serves the queued patient capital at rest. It funds the head —
// the front-most unsatisfied demand that is not declined — or the
// evaluating owner itself (self), and passes beyond the head only if the
// head's owner is known absent (docs/plan/capital-movement.md, rule 1). If
// the other reservations can cover the beneficiary's shortfall, it
// completes the reservation (fundOne) and fires the attendant, whose report
// says whether the wake LANDED — reached a party that will act without any
// further event. Landed: the walk stops, reporting true — the capital is
// committed where the delivery order put it, the wake stands outstanding on
// the recipient ([Demand.wakeOutstanding]) until its owner settles it, and
// the settle is the imminent motion. Missed: the capital stays, the walk
// stops, and the owner's own re-check takes it (rule 4). A declined
// candidate ([Demand.declinedAt]) is skipped: another party's evaluation
// does not fund it until the pool gets new capacity.
//
// Each entry is visited at most once, so the walk is bounded and — running
// only at proven rest, on a deterministic order — idempotent: successive
// evaluations of an unchanged queue land the capital identically, which is
// what makes rest-time reassignment unable to reverse itself. mu must be
// held; the walk runs with the claimant queue empty (its sole caller is the
// stillness evaluation's demand branch, which a standing front claimant
// preempts, and no claimant can arrive while mu is held).
//
//nolint:contextcheck // background context used only for tracing
func (l *ledger) fundWalk(self *Demand) (landed, granted bool) {
	if l.claimants.Front() != nil {
		panic("permits: fund walk with a claimant standing")
	}
	// A present head ends the walk whether or not it was covered.
	tried := false
	for d := l.demands.Front(); d != nil; d = l.demands.Next(d) {
		if d.account.shortfall(d.w) == 0 || d.declined(l) {
			continue
		}
		if d != self && d.absent() {
			continue
		}
		tried = d == self
		if l.fundOne(d, false) {
			granted = true
			landed = l.notifyCompletion(d, self)
			return landed || d != self, granted
		}
		break
	}
	if self != nil && !tried && self.account != nil && l.demands.Owns(self) &&
		self.account.shortfall(self.w) > 0 && l.fundOne(self, false) {
		granted = true
		return l.notifyCompletion(self, self), granted
	}
	return false, granted
}

// fundOne assembles d's shortfall from the queued patient capital: juniors
// behind drain first, deepest-first — they cannot advance before d, so that
// drain costs nothing in service order — then the seniors ahead whose owner
// is known absent, nearest first so the most senior holder is disturbed
// last. A present owner's capital never moves backward, whether it is
// assembling, in motion, or in its driving window
// (docs/plan/capital-movement.md, rule 2). A drained holder keeps its seat
// and is repaid by delivery order, with a fresh completion wake on each
// re-completion. Unless partial is set, nothing moves at all when the
// sources cannot cover the shortfall. Reports whether the reservation
// completed; the caller owes the completion wake (notifyCompletion). mu
// must be held.
//
//nolint:contextcheck // background context used only for tracing
func (l *ledger) fundOne(d *Demand, partial bool) bool {
	a := d.account
	if a == nil || !l.demands.Owns(d) {
		panic("permits: fund of an unregistered demand")
	}
	need := a.shortfall(d.w)
	if need == 0 {
		return false
	}
	if !partial {
		avail := uint64(l.borrowable.Load()) //nolint:gosec // G115: borrowable is never negative
		ahead := true
		for dm := l.demands.Front(); avail < need && dm != nil; dm = l.demands.Next(dm) {
			if dm == d {
				ahead = false
				continue
			}
			if ahead && !dm.lendable() {
				continue
			}
			avail += dm.account.reserved.Load()
		}
		if avail < need {
			if trace.IsEnabled() {
				trace.Logf(context.Background(), "permits.fund",
					"ledger=%p Demand=%p w=%d uncoverable need=%d avail=%d declined=%v", l, d, d.w, need, avail, d.declined(l))
			}
			return false
		}
	}

	// Borrowable first: it is patient capital that belongs to no party, so
	// taking it disturbs nobody (docs/plan/borrowable-capital.md).
	for need > 0 {
		b := uint64(l.borrowable.Load()) //nolint:gosec // G115: borrowable is never negative
		take := min(b, need)
		if take == 0 {
			break
		}
		if l.borrowable.CompareAndSwap(int64(b), int64(b-take)) { //nolint:gosec // G115: take ≤ b
			a.reserved.Add(take)
			need -= take
		}
	}
	for dm := l.demands.Back(); need > 0 && dm != d; dm = l.demands.Prev(dm) {
		need -= l.drain(dm.account, a, need)
	}
	for dm := l.demands.Prev(d); need > 0 && dm != nil; dm = l.demands.Prev(dm) {
		if !dm.lendable() {
			continue
		}
		need -= l.drain(dm.account, a, need)
	}

	if trace.IsEnabled() {
		trace.Logf(context.Background(), "permits.fund",
			"ledger=%p Demand=%p w=%d reserved=%d attended=%v", l, d, d.w, a.reserved.Load(), d.attendant != nil)
	}
	l.refreshAnchor()
	return a.shortfall(d.w) == 0
}

// notifyCompletion fires a completed demand reservation's completion signal
// — the one wake every completing fill, distribution, or fund grant owes —
// and reports whether it landed: reached a party that will act without any
// further event. The wake names the demand ([Wake]): its holder
// settles it by outcome — the claim consumes it, or its forward returns it
// here — and while it stands the demand is outstanding
// ([Demand.wakeOutstanding]), pending motion no bystander may drain.
//
// self is the demand whose owner is the evaluating goroutine itself — the
// party arming, registering, or forwarding, whose own re-check follows this
// section: its completion is landed by construction, fires nothing, and
// records nothing (nobody holds a wake for it; the re-check-to-claim window
// is the unprotected driving window). Any other demand's completion lands
// only through its attendant; one with no attendant was told nothing and
// no attempt is guaranteed, so it does not land — the balance stays
// patient, and the owner's next arm re-evaluates. mu must be held.
//
//nolint:contextcheck // background context used only for tracing
func (l *ledger) notifyCompletion(d, self *Demand) bool {
	if d == self {
		if trace.IsEnabled() {
			trace.Logf(context.Background(), "permits.notify", "ledger=%p Demand=%p completed as its own attendance", l, d)
		}
		return true
	}
	att := d.attendant
	if att == nil {
		// A cycling owner: its own re-presentation is the attendance and
		// its re-check is the taker. Not a landing, not a decline.
		if trace.IsEnabled() {
			trace.Logf(context.Background(), "permits.notify", "ledger=%p Demand=%p completed UNATTENDED, not landed", l, d)
		}
		return false
	}
	if !att.Notify(Wake{d: d, gen: d.gen.Load()}) {
		// a deaf offer changes nothing — the capital stays,
		// and a present owner's own re-check takes it; an absent owner's
		// balance is lendable by rule 2.
		if trace.IsEnabled() {
			trace.Logf(context.Background(), "permits.notify", "ledger=%p Demand=%p completed DEAF absent=%v", l, d, d.absent())
		}
		return false
	}
	// A landing is re-attendance: the taker's attempt is coming, whatever
	// verdict stood before.
	d.wakeOutstanding = true
	return true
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
		avail -= l.give(from, c.account, c.weight, avail, func() { c.waiter.Notify(l.newWake()) })
	}
	for dm := l.demands.Front(); avail > 0 && dm != nil && dm != until; dm = l.demands.Next(dm) {
		avail -= l.give(from, dm.account, dm.w, avail, func() { l.notifyCompletion(dm, until) })
	}
	l.refreshAnchor()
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
// units is queued (docs/plan/pot-at-park.md §The invariant). mu must be
// held.
func (l *ledger) drain(from, to *Account, need uint64) uint64 {
	take := min(from.reserved.Load(), need)
	if take > 0 {
		from.reserved.Add(-take)
		to.reserved.Add(take)
	}
	return take
}
