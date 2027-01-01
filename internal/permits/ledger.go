// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package permits

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/petenewcomb/streampool/internal/dll"
	"github.com/petenewcomb/streampool/internal/pushlist"
	"github.com/petenewcomb/streampool/internal/trace"
)

// ledger is a pool's money model (docs/plan/directed-delivery.md,
// docs/plan/borrowable-capital.md, docs/plan/order-entitlement.md): every
// unit not in use, not in the pot, and not privately drawn is held for the
// waiting parties, in borrowable or in a party's whole reservation, and it
// covers the parties in service order.
//
// The mutex owns all multi-word movement: registration, placing and
// unplacing covers, claims, departure. The lock-free surface is: the
// debit-first in-use counter, the sentinel (the barrier gate and the release
// guard), a release's deposit, a returning parked body's draw from
// borrowable, and the waiting-claimants counter.
type ledger struct {
	// epoch counts new capacity at this pool: a release, a capacity
	// raise, a departing holder's units. A decline at this pool
	// ([Demand.declinedAt]) stands while it is unchanged.
	epoch atomic.Uint64

	mu sync.Mutex

	// pending is the list of demands whose registration waits for the
	// mutex (registerDeferred), linked by whoever holds or next takes the
	// mutex (lock, unlock). No section sees a pending demand.
	pending pushlist.List[*Demand]

	// evalOwed records that a drain linked registrations in this section, so
	// the section owes an evaluation (stillness) if it does not run one;
	// unlock runs it. Guarded by mu.
	evalOwed bool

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

	// overtake counts the units that may still barge past the front party
	// before the walk must deliver to it: the resource's checked-out units
	// less the party's weight when it reached the front — one turnover of
	// the units that may be out beside its share — decremented by every unit
	// a party outside the covered prefix draws from borrowable (a returning
	// parked body, claimParked). Above zero the front party is barged: it is
	// offered its cover and claims it for itself. At or below zero the walk
	// delivers its cover into its reservation (docs/plan/borrowable-capital.md,
	// the bound, PN 2026-12-09). Reset under mu; the decrement is lock-free, so a draw racing
	// the reset counts against whichever party it lands on.
	overtake atomic.Int64

	// declining records that a decline may stand ([Demand.declinedAt]). A
	// release's epoch tick ends every standing decline without the mutex,
	// which moves the party from the second tier back among the present
	// parties and can leave the published threshold short of the order; so
	// while this is set a release takes the section. A decline sets it, in
	// a section; a section's tail clears it when it finds no decline
	// standing.
	declining atomic.Bool

	// anchor publishes the head-most unsatisfied demand, or nil. Nothing in
	// the pool reads it (the sentinel is the barrier gate); the model check
	// and traces do.
	anchor atomic.Pointer[Demand]

	// demands is the registered-admission queue: unstamped demands stand in
	// arrival order, stamped ones in stamp order across the slots their
	// arrivals created (see place). An entry leaves exactly at its claim
	// (claim-only retirement). Guarded by mu.
	demands dll.List[*Demand]

	// claimants is the claim-gate queue, FIFO, ahead of every demand in
	// service order. Entries arrive with empty reservations. Guarded by mu.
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
	l.lock()
	s, ok := l.stillness(nil)
	l.unlock()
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
	l.publishThreshold(l.measure())
	if partyAccount(head) != partyAccount(l.head) {
		var overtake int64
		if head != nil {
			overtake = int64(l.resource.CheckedOut()) - int64(weight) //nolint:gosec // G115: a registered weight
		}
		l.overtake.Store(overtake)
	}
	l.head = head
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

// reached reports whether borrowable b reaches threshold t.
func (l *ledger) reached(t, b int64) bool {
	return t > 0 && b >= t
}

// measure computes the threshold and the floor from the queues and
// borrowable as they stand, without serving anyone: the needs of the
// parties borrowable covers in service order, and those plus the first
// uncovered party's. mu must be held.
func (l *ledger) measure() (threshold, floor int64) {
	b := l.borrowable.Load()
	l.eachShort(func(_ *Claimant, _ *Demand, short uint64) bool {
		need := int64(short) //nolint:gosec // G115: a registered weight
		if floor+need > b {
			threshold = floor + need
			return false
		}
		floor += need
		return true
	})
	return threshold, floor
}

// hinted reports whether the party carries the hint of an offer's wake.
func hinted(c *Claimant, d *Demand) bool {
	if c != nil {
		return c.offered.Load()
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

// within reports whether the party, claimant c or demand d, stands at or
// before the boundary: the authority for an offered party's draw, since the
// hint it carries is never swept and may outlive its cover. mu must be held.
func (l *ledger) within(c *Claimant, d *Demand) bool {
	if l.boundary == nil || (d != nil && d.secondTier(l)) {
		return false
	}
	found := false
	l.eachParty(func(oc *Claimant, od *Demand, _ uint64) bool {
		if (c != nil && oc == c) || (d != nil && od == d) {
			found = true
			return false
		}
		return !samePart(l.boundary, oc, od)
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
// presented demands in seat order, then second-tier demands in seat order —
// with its shortfall, until visit returns false. mu
// must be held.
func (l *ledger) eachParty(visit func(c *Claimant, d *Demand, short uint64) bool) {
	for c := l.claimants.Front(); c != nil; c = l.claimants.Next(c) {
		if !visit(c, nil, c.account.shortfall(c.weight)) {
			return
		}
	}
	second := false
	for d := l.demands.Front(); d != nil; d = l.demands.Next(d) {
		if d.passOver(l) {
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
		if d.passedOver && !visit(nil, d, d.account.shortfall(d.w)) {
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

// unplaceBeyond returns placed covers to borrowable when placed covers may
// move, as the committed ledger moved placed units
// (docs/plan/order-entitlement.md, rule 2, PN 2026-12-10); otherwise they
// are held, and this returns at once.
//
//   - At rest — nothing in use and no landed wake outstanding (the fund
//     walk) — the capital the pool holds for the waiting parties, borrowable
//     and the placed covers, covers the parties in service order, and every
//     placed party behind the first one it does not cover gives its cover
//     back. self, the evaluating owner's own demand, keeps a cover the
//     stillness walk placed for it past an uncoverable head (rule 1's
//     exception).
//   - When the front claimant stands short and borrowable cannot cover it
//     (the claimant recall), placed covers return tail first — demands,
//     then the claimants behind it — until borrowable covers it.
//
// mu must be held.
func (l *ledger) unplaceBeyond(self *Demand) {
	switch {
	case l.atRest():
		l.unplaceByOrder(self)
	case l.frontClaimantShort():
		l.recallToFront()
	}
}

// unplaceByOrder is unplaceBeyond at rest. mu must be held.
func (l *ledger) unplaceByOrder(self *Demand) {
	total := l.borrowable.Load()
	l.eachParty(func(c *Claimant, d *Demand, short uint64) bool {
		if short == 0 {
			total += int64(accountOf(d, c).reserved.Load()) //nolint:gosec // G115: a registered weight
		}
		return true
	})
	var cum int64
	beyond, moved := false, false
	l.eachParty(func(c *Claimant, d *Demand, short uint64) bool {
		if !beyond {
			cum += int64(partyWeight(c, d)) //nolint:gosec // G115: a registered weight
			beyond = cum > total
		}
		if beyond && short == 0 && (d == nil || d != self) {
			l.unplace(accountOf(d, c))
			moved = true
		}
		return true
	})
	if moved {
		l.refreshAnchor()
	}
}

// recallToFront returns placed covers to borrowable, tail first, until
// borrowable covers the front claimant: units behind the front cannot
// advance their own holders until the front completes, so moving them
// forward costs their holders nothing in service order
// (docs/plan/directed-delivery.md §The drain discipline). The front
// claimant stands short. mu must be held.
func (l *ledger) recallToFront() {
	front := l.claimants.Front()
	need := int64(front.account.shortfall(front.weight)) //nolint:gosec // G115: a registered weight
	moved := false
	for d := l.demands.Back(); d != nil && l.borrowable.Load() < need; d = l.demands.Prev(d) {
		if d.account.shortfall(d.w) == 0 {
			l.unplace(d.account)
			moved = true
		}
	}
	for c := l.claimants.Back(); c != nil && c != front && l.borrowable.Load() < need; c = l.claimants.Prev(c) {
		if c.account.shortfall(c.weight) == 0 {
			l.unplace(c.account)
			moved = true
		}
	}
	if moved {
		l.refreshAnchor()
	}
}

// unplace returns a placed cover to borrowable. mu must be held.
func (l *ledger) unplace(a *Account) {
	l.borrowable.Add(int64(a.reserved.Swap(0))) //nolint:gosec // G115: a registered weight
}

// frontClaimantShort reports whether the front claimant stands short. mu
// must be held.
func (l *ledger) frontClaimantShort() bool {
	c := l.claimants.Front()
	return c != nil && c.account.shortfall(c.weight) > 0
}

// atRest reports whether nothing is in use and no placed demand's landed
// wake is outstanding: no release and no claim is coming. mu must be held.
func (l *ledger) atRest() bool {
	if l.inUse.Load() != 0 {
		return false
	}
	for d := l.demands.Front(); d != nil; d = l.demands.Next(d) {
		if d.wakeOutstanding && d.account.shortfall(d.w) == 0 {
			return false
		}
	}
	return true
}

// partyWeight is the weight of the party, claimant c or demand d.
func partyWeight(c *Claimant, d *Demand) uint64 {
	if c != nil {
		return c.weight
	}
	return d.w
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
// its maker. While an uncovered party stands it also draws from the
// pot what that party lacks, so no unit rests there beside it. self is the
// demand whose owner is the evaluating goroutine (notifyCompletion). mu must
// be held.
func (l *ledger) publish(self *Demand) {
	for {
		l.unplaceBeyond(self)
		threshold, floor, delivered, ok := l.serve(self)
		if delivered {
			l.refreshAnchor() // the front party may have changed, and its allowance with it
		}
		if !ok {
			// A lock-free draw took a delivery's units, or the front party
			// was handed its cover: walk again, by the new front's allowance.
			continue
		}
		l.publishThreshold(threshold, floor)
		if l.declining.Load() {
			l.declining.Store(l.anyDeclined())
		}
		if trace.IsEnabled() {
			trace.Logf(context.Background(), "permits.publish", "ledger=%p threshold=%d floor=%d borrowable=%d overtake=%d",
				l, threshold, floor, l.borrowable.Load(), l.overtake.Load())
		}
		b := l.borrowable.Load()
		if l.reached(threshold, b) || b < floor {
			continue
		}
		if threshold > 0 {
			// Publish, then sweep, as a registering party does: the party was
			// not published as uncovered until now (its cover was drawn from
			// borrowable meanwhile), so releases may have put their units in
			// the pot, and with nothing in use no other release would come.
			want := threshold - b
			if got := l.resource.TryAcquireUpTo(int(want)); got > 0 {
				l.borrowable.Add(int64(got))
				continue
			}
		}
		if threshold == 0 && b > floor {
			// Nobody waiting needs it: free capacity, for arrivals.
			if !l.borrowable.CompareAndSwap(b, floor) {
				continue
			}
			l.resource.Release(int(b - floor))
		}
		return
	}
}

// serve walks the parties in service order with a running total against
// borrowable, and serves each one standing short that the total covers. A
// party is offered its cover — woken to claim it for itself, the cover
// resting in borrowable where a returning parked body may still take it —
// unless the cover must be placed in its reservation: the front party whose
// allowance is spent or that stands at rest (nothing in use), a party whose offer does not land, a second-tier
// party (declined, or its owner known absent: placed, never offered), and
// the evaluating goroutine's own demand (its re-check reads the result). A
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
	b := l.borrowable.Load()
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
		if floor+need > b {
			threshold = floor + need
			return false
		}
		place := false
		switch {
		case front && (l.overtake.Load() <= 0 || l.inUse.Load() == 0):
			// Overtaken, or at rest: with nothing in use no release is
			// coming to make an offer again, so an offer the owner looked
			// at and missed would stand unanswered. Placing fires the
			// completion wake, and a landed one is motion.
			place = true
		case c != nil:
			if !offered {
				// A claimant not parked looks for itself when it parks: its
				// look either finds the cover or records that it lost it
				// (awaitClaim), so the next restore is offered afresh.
				c.waiter.Notify(l.newWake())
				c.offered.Store(true)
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
			c.offered.Store(false)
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

// barged spends n units of the front party's allowance: a party outside
// the covered prefix drew them from borrowable ahead of it.
func (l *ledger) barged(n uint64) {
	l.overtake.Add(-int64(n)) //nolint:gosec // G115: a registered weight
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
// comes off, and the units go where releaseUnits sends them.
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
			have, deposited = 0, true
			continue // re-read the sentinel after the deposit
		}
		enter := false
		switch {
		case t < 0:
			// A section is answering a crossing; it reads borrowable again
			// after it publishes, so the deposit is seen.
		case l.reached(t, l.borrowable.Load()):
			if !l.sentinel.CompareAndSwap(t, -t) {
				continue
			}
			enter = true
		}
		// A deposit that idles the pool — nothing in use, a party still
		// uncovered — is the premises-true transition the stillness proof
		// judges (a party no capacity can ever cover is refused there).
		// A tick that ends a decline reorders the parties (declining).
		if enter || (deposited && l.inUse.Load() == 0) || l.declining.Load() {
			l.lock()
			l.entering = enter
			s, ok := l.stillness(nil)
			l.entering = false
			l.unlock()
			l.consult(s, ok)
		}
		return
	}
}

// anyDeclined reports whether a registered demand's decline stands. mu
// must be held.
func (l *ledger) anyDeclined() bool {
	for d := l.demands.Front(); d != nil; d = l.demands.Next(d) {
		if d.declined(l) {
			return true
		}
	}
	return false
}

// sweepPot draws from the pot whatever borrowable lacks toward the
// outstanding shortfalls — the registration-side arm that closes the
// draw/register race (docs/plan/directed-delivery.md §The Resource
// taxonomy), run after the registering party is published, and a capacity
// raise's delivery. The section's walk covers the parties by order. mu must
// be held.
func (l *ledger) sweepPot() {
	need := int64(l.totalShortfall()) - l.borrowable.Load() //nolint:gosec // G115: bounded by registered weights
	if need <= 0 {
		return
	}
	if got := l.resource.TryAcquireUpTo(int(need)); got > 0 {
		l.borrowable.Add(int64(got))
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

// notifyCompletion fires a completed demand reservation's completion signal
// — the one wake every placement owes —
// and reports whether it landed: reached a party that will act without any
// further event. The wake names the demand ([Wake]): its holder
// settles it by outcome — the claim consumes it, or its forward returns it
// here — and while it stands the demand is outstanding
// ([Demand.wakeOutstanding]), pending motion that defers stillness.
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
