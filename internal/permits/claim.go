// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package permits

import (
	"context"

	"github.com/petenewcomb/streampool/internal/trace"
)

// This file is the admission lifecycle over the ledger: reserve at arrival,
// claim at the run boundary, depart on abandonment. The claim retires a
// registered demand — always and only — which makes the ledger's structures
// an exact partition: demand queue = registered admissions not yet running,
// claimant queue = parties blocked at the run boundary, in-use = running
// bodies (docs/plan/directed-delivery.md §Queue membership and retirement).

// tryReserve attempts an arrival's happy-path reservation: draw up to w
// from the pot in one atomic step. It returns the amount drawn — w means
// the reservation is whole and stays private to the caller's handle (no
// account, no queue, no mutex); anything less is the caller's cue to
// register, carrying the partial draw.
func (l *ledger) tryReserve(w uint64) uint64 {
	drawn, _ := l.tryReserveBarred(w)
	return drawn
}

// tryReserveBarred is tryReserve that also reports whether the draw was
// barred: a waiting party stood uncovered (the sentinel was set), so the
// pot was the queue's. A short draw that was not barred found the pot
// empty. Candidate A's trigger T1 reads it (WORKING_NOTES PN 10-24).
func (l *ledger) tryReserveBarred(w uint64) (uint64, bool) {
	// While a waiting party stands uncovered, the pot's contents are the
	// queue's, not a newcomer's — no jumping. When every waiting party's
	// cover is set aside in borrowable, which a newcomer cannot draw, the
	// pot is free capacity and the newcomer jumps nobody
	// (docs/plan/borrowable-capital.md, the barrier follows the threshold).
	// A crossing in progress does not shut the gate: capital has reached
	// the threshold, so the party that stood uncovered is about to be
	// covered, and the mark stands for the entrant's whole wait on the
	// mutex — arrivals refused for that long register, and their sections
	// lengthen the wait. An arrival may pass a party beyond the one being
	// covered for the length of one crossing; it takes only the pot.
	if l.sentinel.Load() > 0 {
		return 0, true
	}
	//nolint:gosec // G115: w is a registered weight; the draw is 0..w
	return uint64(l.resource.TryAcquireUpTo(int(w))), false
}

// register turns a short arrival into a registered demand: the partial
// draw joins borrowable — a reservation is whole or empty
// (docs/plan/order-entitlement.md, rule 3) — the demand links into the
// queue (place), and the mutex-side pot sweep closes the window between the
// lock-free draw and the registration (a release that raced the arrival
// re-derives here). The section's walk covers the parties by order, this
// one included. The demand stays queued until its claim.
//
//nolint:contextcheck // background context used only for tracing
func (l *ledger) register(d *Demand, a *Account, w, drawn, stamp uint64) {
	prepareRegistration(d, a, w, drawn, stamp)
	l.lock()
	l.registerLocked(d)
	s, ok := l.stillness(d)
	l.unlock()
	if trace.IsEnabled() {
		trace.Logf(context.Background(), "permits.register",
			"ledger=%p Demand=%p Account=%p w=%d drawn=%d stamp=%d reserved=%d",
			l, d, a, w, drawn, stamp, a.reserved.Load())
	}
	l.consult(s, ok)
}

// prepareRegistration stamps a registering demand's owner-written fields,
// before it is linked or pushed for a deferred registration.
func prepareRegistration(d *Demand, a *Account, w, drawn, stamp uint64) {
	d.account = a
	d.w = w
	d.stamp = stamp
	d.drawn = drawn
	d.wakeOutstanding = false // born with no wake owed
	d.declinedAt = 0
	d.offered.Store(false)
}

// registerLocked links a prepared demand: its partial draw joins borrowable,
// it takes its place in the queue, and the pot sweep closes the window
// between the lock-free draw and the registration. Publish, then sweep: the
// registering side's arm of the race-closing pair with a release's pot
// deposit (releaseUnits). A release that deposits after this sweep re-reads
// the sentinel after its deposit and finds this party published, so one
// side always sees the other. mu must be held.
func (l *ledger) registerLocked(d *Demand) {
	if d.drawn > 0 {
		l.borrowable.Add(int64(d.drawn)) //nolint:gosec // G115: a 0..w draw
		d.drawn = 0
	}
	d.gen.Add(1)
	d.account.standing = standingDemand
	l.place(d)
	l.refreshAnchor()
	l.sweepPot()
	l.refreshAnchor()
}

// registerDeferred registers d without waiting for the mutex
// (docs/plan/order-entitlement.md, deferred registration; PN 2026-12-12): a
// relaying attempt — a scheduler worker's — must not block on the ledger,
// or a crowd of workers convoys on it. The prepared demand, its attendant
// already armed, is pushed on the pending list, and whoever holds or next
// takes the mutex links it (lock, unlock); if the mutex is free now, this
// call takes it and links it itself. The evaluation that follows does not
// know the owner (self is nil): a completion fires the attendant, which a
// relaying owner's attempt in flight counts and re-presents.
func (l *ledger) registerDeferred(d *Demand) {
	for {
		head := l.pending.Load()
		d.pendingNext = head
		if l.pending.CompareAndSwap(head, d) {
			break
		}
	}
	if !l.mu.TryLock() {
		return // the holder's unlock links it
	}
	l.drainPendingLocked()
	s, ok := l.stillness(nil)
	l.unlock()
	l.consult(s, ok)
}

// drainPendingLocked links every demand on the pending list, in the order
// they were pushed, and owes the section's evaluation. mu must be held.
func (l *ledger) drainPendingLocked() {
	head := l.pending.Swap(nil)
	if head == nil {
		return
	}
	var rev *Demand
	for d := head; d != nil; {
		next := d.pendingNext
		d.pendingNext = rev
		rev, d = d, next
	}
	for d := rev; d != nil; {
		next := d.pendingNext
		d.pendingNext = nil
		l.registerLocked(d)
		d = next
	}
	l.evalOwed = true
}

// lock takes the mutex and links the pending registrations first, so no
// section sees a pending demand: every section's view of the queues and of
// borrowable includes them.
func (l *ledger) lock() {
	l.mu.Lock()
	l.drainPendingLocked()
}

// unlock releases the mutex, then takes it again for registrations pushed
// meanwhile, or for an evaluation a drain owed that the section did not run:
// a deferred registration's pusher tries the mutex after its push, and a
// holder re-checks the list after its release, so one of them links it.
//
//nolint:contextcheck // background context used only for tracing
func (l *ledger) unlock() {
	owed := l.evalOwed
	l.mu.Unlock()
	for owed || l.pending.Load() != nil {
		if !l.mu.TryLock() {
			return // the holder's unlock re-checks
		}
		l.drainPendingLocked()
		s, ok := l.stillness(nil)
		owed = l.evalOwed
		l.mu.Unlock()
		l.consult(s, ok)
	}
}

// place links a registering demand into the demand queue. An unstamped
// demand joins at the tail (arrival order). A stamped demand joins the
// queue's stamped occupants in stamp order — the chronological interleave
// by contention entry that gives every pool the same relative order over
// the same contenders — without moving any unstamped entry: the newcomer
// takes the slot of the frontmost occupant bearing a greater stamp, each
// greater-stamp occupant shifts back one stamped slot, and the largest
// lands in a fresh slot at the tail. The tailward scan stops at the first
// smaller stamp and asserts stamp order along the way: the invariant every
// placement preserves — stamped occupants in stamp order — is what
// justifies stopping there. mu must be held.
func (l *ledger) place(d *Demand) {
	if d.stamp == 0 {
		l.demands.PushBack(d)
		return
	}
	var bumped *Demand // frontmost occupant with a greater stamp
	var prev uint64    // last stamp seen scanning tailward (0 = none yet)
	for e := l.demands.Back(); e != nil; e = l.demands.Prev(e) {
		if e.stamp == 0 {
			continue
		}
		if prev != 0 && e.stamp >= prev {
			panic("permits: stamped demands out of stamp order")
		}
		prev = e.stamp
		if e.stamp < d.stamp {
			break
		}
		bumped = e
	}
	if bumped == nil {
		l.demands.PushBack(d)
		return
	}
	l.demands.InsertBefore(d, bumped)
	for cur := bumped; ; {
		next := l.nextStamped(cur)
		l.demands.Remove(cur)
		if next == nil {
			l.demands.PushBack(cur)
			return
		}
		l.demands.InsertBefore(cur, next)
		cur = next
	}
}

// nextStamped returns the nearest stamped demand tailward of d, or nil. mu
// must be held; d must be linked.
func (l *ledger) nextStamped(d *Demand) *Demand {
	for e := l.demands.Next(d); e != nil; e = l.demands.Next(e) {
		if e.stamp != 0 {
			return e
		}
	}
	return nil
}

// claimPrivate converts a whole private reservation to in-use: pure
// accounting, atomics only — the units were drawn from the pot at reserve
// time and no other party can see them.
//
//nolint:contextcheck // background context used only for tracing
func (l *ledger) claimPrivate(w uint64) {
	if trace.IsEnabled() {
		trace.Logf(context.Background(), "permits.claimPrivate", "ledger=%p w=%d", l, w)
	}
	l.inUse.Add(int64(w)) //nolint:gosec // G115: w came from a validated int weight
}

// claimRegistered runs a registered admission's claim at the run boundary:
// one mutex section in which success retires the demand, and a miss retires
// it and registers the claimant in its place. It returns the claimant to
// block on, or nil when the claim went through. A claim that finds its
// cover gone blocks here, where it outranks every demand.
//
//nolint:contextcheck // background context used only for tracing
func (l *ledger) claimRegistered(d *Demand) *Claimant {
	// Debit-first: a mid-claim unit over-counts, never under.
	l.inUse.Add(int64(d.w)) //nolint:gosec // G115: registered weights come from validated int weights
	l.lock()
	if !l.demands.Owns(d) {
		// A refusing commit retired the registration before the claim
		// arrived: refund the debit and let the owner read the latched
		// verdict ([Demand.Refused]).
		l.inUse.Add(-int64(d.w)) //nolint:gosec // G115: same bound
		l.unlock()
		return nil
	}
	// An offered party's claim takes the cover the ledger set aside for
	// it; a party not offered may not: borrowable is the claimants' and the
	// covered prefix's (docs/plan/borrowable-capital.md). The hint says the
	// party was woken for cover; its standing at or before the boundary
	// says the cover is still its own.
	short := d.account.shortfall(d.w)
	draw := short > 0 && d.offered.Load() && l.within(nil, d)
	l.retreat(d)
	l.demands.Remove(d)
	d.gen.Add(1) // retirement: in-flight wakes for this registration go inert
	if draw {
		l.drawBorrowable(d.account, short)
	}
	d.offered.Store(false)
	c := l.gateClaim(d.account, d.w)
	s, ok := l.stillness(nil)
	l.unlock()
	d.pool.Store(nil) // the claim retires the demand, hit or miss
	if trace.IsEnabled() {
		trace.Logf(context.Background(), "permits.claimRegistered", "ledger=%p Demand=%p miss=%v", l, d, c != nil)
	}
	l.consult(s, ok)
	return c
}

// claimParked runs a returning parked body's claim: its reservation converts
// whole, or the party joins the claimant queue at the tail — behind every
// queued claimant, in service order — to wait for its units to come home.
//
//nolint:contextcheck // background context used only for tracing
func (l *ledger) claimParked(a *Account, w uint64) *Claimant {
	l.inUse.Add(int64(w)) //nolint:gosec // G115: w came from a validated int weight
	// A returning parked body is a claimant, and claimants draw borrowable
	// lock-free (docs/plan/borrowable-capital.md): the units the workload
	// held for it are its own to take, ahead of every demand. Only a
	// shortfall borrowable cannot cover enters the mutex.
	if short := a.shortfall(w); l.takeBorrowable(short) {
		l.barged(short)
		// Whole: the partial the caller carried converts with the draw.
		a.reserved.Add(-(w - short))
		if trace.IsEnabled() {
			trace.Logf(context.Background(), "permits.claimParked", "ledger=%p Account=%p w=%d borrowable", l, a, w)
		}
		if l.borrowable.Load() < l.floor.Load() {
			// The draw took an offered party's cover: a section finds that
			// party uncovered and publishes the threshold that covers and
			// offers it afresh. The floor is read after the draw, as the
			// section reads borrowable after it publishes the floor, so
			// one of the two sees the other.
			l.lock()
			s, ok := l.stillness(nil)
			l.unlock()
			l.consult(s, ok)
		}
		return nil
	}
	l.lock()
	if short := a.shortfall(w); short > 0 && l.drawBorrowable(a, short) {
		l.barged(short)
	}
	c := l.gateClaim(a, w)
	s, ok := l.stillness(nil)
	l.unlock()
	if trace.IsEnabled() {
		trace.Logf(context.Background(), "permits.claimParked", "ledger=%p Account=%p w=%d miss=%v", l, a, w, c != nil)
	}
	l.consult(s, ok)
	return c
}

// gateClaim is the run boundary's shared body: convert a whole reservation
// to in-use, or refund the debit and register the party as a claimant. mu
// must be held, the debit already taken.
func (l *ledger) gateClaim(a *Account, w uint64) *Claimant {
	if a.shortfall(w) == 0 {
		a.reserved.Add(-w)
		a.standing = standingNone
		l.refreshAnchor()
		return nil
	}
	// Refund the debit; the claimant re-debits when whole. A partial the
	// party carried (a returning parked body's pot draw) joins borrowable:
	// a reservation is whole or empty (docs/plan/order-entitlement.md).
	l.inUse.Add(-int64(w))                      //nolint:gosec // G115: validated int weight
	l.borrowable.Add(int64(a.reserved.Swap(0))) //nolint:gosec // G115: a 0..w balance
	c := claimantPool.Get()
	c.account = a
	c.weight = w
	c.offered.Store(false)
	a.standing = standingClaimant
	l.claimants.PushBack(c)
	l.waitingClaimants.Add(1)
	// Publish, then sweep: the registering side's arm of the race-closing
	// pair (see register).
	l.refreshAnchor()
	l.sweepPot()
	l.refreshAnchor()
	return c
}

// awaitClaim blocks a claimant until its reservation is whole and converts
// it to in-use (claimed true; the frame is spent), the resource refuses it
// at stillness (err non-nil, terminal; the frame is spent and its balance
// already settled home — the caller must NOT depart it), or done fires
// (claimed false, err nil; the caller owns the subsequent departure). The
// completion wake means whole or refused-terminal, never arbitrate, so the
// woken retry misses only if the order moved the cover to a party ahead
// between the wake and the retry — it then re-parks, still at its place in the claimant queue. A
// received wake is held across the retry: the conversion consumes it, and
// every other outcome forwards it (used-or-forwarded — for the re-park and
// refused arms the forwarded evaluation is a no-op at rest, since the
// intervening motion already ran its own). A wake received late, as the park
// withdrew, is forwarded on the refused and whole arms, and held otherwise.
func (l *ledger) awaitClaim(c *Claimant, done <-chan struct{}) (claimed bool, err error) {
	var held Wake
	for {
		var refused error
		whole, lost := false, false
		n, received := c.waiter.WaitFunc(
			func() bool {
				if refused = c.refused.get(); refused != nil {
					return false
				}
				short := c.account.shortfall(c.weight)
				whole = short == 0 || uint64(l.borrowable.Load()) >= short //nolint:gosec // G115: borrowable is never negative
				if whole {
					return false
				}
				held.Forward() // parking again: the held wake's attempt did not convert
				held = Wake{}
				// Offered a cover that is gone: a lock-free draw took it
				// and no section saw the break, so a refill may restore it
				// unseen. Record the loss before parking (one offer per
				// cover, "until the cover is broken and restored",
				// docs/plan/borrowable-capital.md, The bound).
				lost = c.offered.Load()
				return !lost
			},
			func(ch <-chan Wake) (Wake, bool) {
				select {
				case n := <-ch:
					return n, true
				case <-done:
					return Wake{}, false
				}
			},
		)
		switch {
		case lost:
			l.coverLost(c)
		case refused != nil:
			// The refusing commit already retired the frame from the queue
			// and settled its balance; reading the verdict spends it.
			n.Forward()
			held.Forward()
			claimantPool.Release(c)
			return false, refused
		case whole:
			n.Forward()
			if l.finishClaim(c) {
				return true, nil // the conversion consumes the held wake
			}
			// the order moved the cover, or a returning parked body drew it
		case received:
			held = n
		default:
			return false, nil
		}
	}
}

// coverLost records, in a section, that claimant c looked for its offered
// cover and found it gone: the hint is cleared, so the walk offers the
// next cover afresh, and the section publishes the threshold that a
// restoring deposit crosses (or offers at once, if the cover is back).
//
//nolint:contextcheck // background context used only for tracing
func (l *ledger) coverLost(c *Claimant) {
	l.lock()
	b := uint64(l.borrowable.Load()) //nolint:gosec // G115: borrowable is never negative
	if c.offered.Load() && b < c.account.shortfall(c.weight) {
		c.offered.Store(false)
	}
	l.publish(nil)
	l.unlock()
}

// finishClaim retires a satisfied claimant: the reservation converts to
// in-use and the frame leaves the queue. The wholeness re-check runs under
// the mutex — a cover the order moved after the caller's lock-free check
// sends the claimant back to its park, still at its place in the queue.
//
//nolint:contextcheck // background context used only for tracing
func (l *ledger) finishClaim(c *Claimant) bool {
	l.lock()
	if short := c.account.shortfall(c.weight); short > 0 {
		// A claimant that is neither the front party nor offered takes
		// capital ahead of the front: a barging.
		offered := c.offered.Load() && l.within(c, nil)
		passes := partyAccount(l.head) != c.account && !offered
		if !l.drawBorrowable(c.account, short) {
			l.unlock()
			return false
		}
		if passes {
			l.barged(short)
		}
	}
	c.account.reserved.Add(-c.weight)
	c.account.standing = standingNone
	l.inUse.Add(int64(c.weight)) //nolint:gosec // G115: validated int weight
	l.retreat(c)
	l.claimants.Remove(c)
	l.waitingClaimants.Add(-1)
	l.refreshAnchor()
	s, ok := l.stillness(nil)
	if trace.IsEnabled() {
		trace.Logf(context.Background(), "permits.finishClaim", "ledger=%p Claimant=%p w=%d", l, c, c.weight)
	}
	l.unlock()
	claimantPool.Release(c)
	l.consult(s, ok)
	return true
}

// depart settles a party that will never run: its reserved units flow home
// by the delivery order and its account closes — all in one mutex section.
// Departure is the one unified owner-departure rule; every abandonment path
// (cancelled claim, freed-without-executing, walk-away) is this settlement
// seen from a different call site (WORKING_NOTES teardown settlement,
// items 1-4). Tolerates a frame the refusing commit already retired (the
// owner departed concurrently with a refusal it never read): the account is
// then already settled and the queues already clear.
//
//nolint:contextcheck // background context used only for tracing
func (l *ledger) depart(d *Demand, c *Claimant) {
	l.lock()
	if d != nil && l.demands.Owns(d) {
		l.retreat(d)
		l.demands.Remove(d)
		d.gen.Add(1) // retirement: in-flight wakes for this registration go inert
	}
	if c != nil && l.claimants.Owns(c) {
		l.retreat(c)
		l.claimants.Remove(c)
		l.waitingClaimants.Add(-1)
	}
	a := accountOf(d, c)
	if a != nil && !a.closed.Load() {
		l.settle(a)
	}
	l.refreshAnchor()
	s, ok := l.stillness(nil)
	l.unlock()
	if d != nil {
		d.pool.Store(nil)
		d.account = nil
	}
	if c != nil {
		claimantPool.Release(c)
	}
	if trace.IsEnabled() {
		trace.Logf(context.Background(), "permits.depart", "ledger=%p Demand=%p Claimant=%p", l, d, c)
	}
	l.consult(s, ok)
}

// settle routes a departed party's held cover home and closes its account:
// the cover joins borrowable, where the section's walk covers the rest by
// order, and the close is the last act. mu must be held.
//
//nolint:contextcheck // background context used only for tracing
func (l *ledger) settle(a *Account) {
	if a.closed.Load() {
		panic("permits: account closed twice")
	}
	if home := a.reserved.Swap(0); home > 0 {
		l.epoch.Add(1)                // a departing holder's units are new capacity for the rest
		l.borrowable.Add(int64(home)) //nolint:gosec // G115: a registered weight
	}
	a.standing = standingNone
	if a.reserved.Load() != 0 {
		panic("permits: nonzero ledger at the closing store")
	}
	a.closed.Store(true)
}

// settleExited settles one account taken by an exiting body's anchor Close:
// the party will never return, so its ledger routes home now rather than at
// the meta's recycle. A chain holds at most one account per pool, so each
// account settles in one section of its own pool's mutex. An account already
// closed by an earlier departure is terminally zero — nothing to do.
//
//nolint:contextcheck // background context used only for tracing
func (l *ledger) settleExited(a *Account) {
	var s consultSnapshot
	var ok bool
	l.lock()
	if !a.closed.Load() {
		l.settle(a)
		l.refreshAnchor()
		s, ok = l.stillness(nil)
	}
	l.unlock()
	l.consult(s, ok)
}

// accountOf returns the departing party's account from whichever frame
// carries it.
func accountOf(d *Demand, c *Claimant) *Account {
	if c != nil {
		return c.account
	}
	if d != nil {
		return d.account
	}
	return nil
}
