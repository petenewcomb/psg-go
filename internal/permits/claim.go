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
// register, carrying the partial draw as its reservation's starting
// balance.
func (l *ledger) tryReserve(w uint64) uint64 {
	// While any reservation ahead stands short, the pot's contents are the
	// queue's, not a newcomer's — first come once the queue is clear, no
	// jumping while it isn't. The pot-empty invariant makes this nearly
	// vacuous at rest (a standing shortfall implies an empty pot); the one
	// anchor load closes the transient delivery windows where units sit in
	// the pot en route to the queue. A claimant shortfall needs no separate
	// check: it too implies an empty pot.
	if l.anchor.Load() != nil {
		return 0
	}
	return uint64(l.resource.TryAcquireUpTo(int(w))) //nolint:gosec // G115: w is a registered weight; the draw is 0..w
}

// register turns a short arrival into a registered demand: its account takes
// the partial draw as the reservation's starting balance, the demand links
// at the queue's tail, and the mutex-side pot sweep closes the window
// between the lock-free draw and the registration (a release that raced the
// arrival re-derives here). Registration is an idling transition, so the
// partial draw distributes to the queue's standing shortfalls before
// anything else — a junior holding units while seniors stand short is the
// front-loaded shape's violation, repaired at the moment it would arise.
// The demand stays queued until its claim.
//
//nolint:contextcheck // background context used only for tracing
func (l *ledger) register(d *Demand, a *Account, w, drawn uint64) {
	d.account = a
	d.w = w
	if drawn > 0 {
		a.reserved.Add(drawn)
	}
	l.mu.Lock()
	a.standing = standingDemand
	l.demands.PushBack(d)
	l.distribute(a, d)
	l.sweepPot()
	l.recallToFront()
	l.refreshAnchor()
	s, ok := l.stillness()
	l.mu.Unlock()
	if trace.IsEnabled() {
		trace.Logf(context.Background(), "permits.register",
			"ledger=%p Demand=%p Account=%p w=%d drawn=%d reserved=%d", l, d, a, w, drawn, a.reserved.Load())
	}
	l.consult(s, ok)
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
// block on, or nil when the claim went through. A drain racing the claim
// just blocks the claim here, where it outranks every demand.
//
//nolint:contextcheck // background context used only for tracing
func (l *ledger) claimRegistered(d *Demand) *Claimant {
	// Debit-first: a mid-claim unit over-counts, never under.
	l.inUse.Add(int64(d.w)) //nolint:gosec // G115: registered weights come from validated int weights
	l.mu.Lock()
	if !l.demands.Owns(d) {
		// A refusing commit retired the registration before the claim
		// arrived: refund the debit and let the owner read the latched
		// verdict ([Demand.Refused]).
		l.inUse.Add(-int64(d.w)) //nolint:gosec // G115: same bound
		l.mu.Unlock()
		return nil
	}
	l.demands.Remove(d)
	c := l.gateClaim(d.account, d.w)
	s, ok := l.stillness()
	l.mu.Unlock()
	d.pool.Store(nil) // the claim retires the demand, hit or miss
	if trace.IsEnabled() {
		trace.Logf(context.Background(), "permits.claimRegistered", "ledger=%p Demand=%p miss=%v", l, d, c != nil)
	}
	l.consult(s, ok)
	return c
}

// privatize takes a registered admission's whole reservation into its
// holder's attempt-scoped custody (docs/plan/pot-at-park.md §Postpone):
// the balance stays in reserved, so the entry keeps its queue position
// reading as a satisfied-prefix member, and drains can no longer reach
// it. It reports whether custody was taken; false means the reservation
// is short (a drain won the race — the attempt waits here) or the
// registration was retired (the owner distinguishes by d.Refused). The
// section needs no evaluation tail: no balance moves and no shortfall is
// published.
func (l *ledger) privatize(d *Demand) bool {
	l.mu.Lock()
	if !l.demands.Owns(d) || d.account.shortfall(d.w) > 0 {
		l.mu.Unlock()
		return false
	}
	d.account.privatized = true
	l.mu.Unlock()
	return true
}

// claimPrivatized runs the run-boundary claim of a privatized entry: the
// balance is already in holder custody, so the claim cannot miss — one
// mutex section converts it to in-use and retires the registration
// (claim-only retirement). false means the registration was already
// retired; the owner distinguishes by d.Refused.
//
//nolint:contextcheck // background context used only for tracing
func (l *ledger) claimPrivatized(d *Demand) bool {
	// Debit-first: a mid-claim unit over-counts, never under.
	l.inUse.Add(int64(d.w)) //nolint:gosec // G115: registered weights come from validated int weights
	l.mu.Lock()
	if !l.demands.Owns(d) {
		l.inUse.Add(-int64(d.w)) //nolint:gosec // G115: same bound
		l.mu.Unlock()
		return false
	}
	a := d.account
	a.privatized = false
	a.reserved.Add(-d.w)
	a.standing = standingNone
	l.demands.Remove(d)
	l.refreshAnchor()
	s, ok := l.stillness()
	l.mu.Unlock()
	d.pool.Store(nil)
	if trace.IsEnabled() {
		trace.Logf(context.Background(), "permits.claimPrivatized", "ledger=%p Demand=%p w=%d", l, d, d.w)
	}
	l.consult(s, ok)
	return true
}

// returnPrivatized ends a postponed attempt's custody of a standing
// entry: the bit clears and the balance re-enters the delivery order
// from the entry's own queue position — claimants and senior shortfalls
// are served, and what the front would have handed straight back stays
// home in place (keep-when-front, with no self-fill and so no spurious
// completion wake). The entry stands on as an ordinary reservation
// (docs/plan/pot-at-park.md §Postpone).
func (l *ledger) returnPrivatized(d *Demand) {
	l.mu.Lock()
	if !l.demands.Owns(d) {
		l.mu.Unlock()
		return
	}
	d.account.privatized = false
	l.distribute(d.account, d)
	l.recallToFront()
	s, ok := l.stillness()
	l.mu.Unlock()
	l.consult(s, ok)
}

// returnReserved ends a postponed attempt's custody of a pot-drawn
// private reservation. With an anchor standing the work registers with
// the draw as a whole starting balance — the units enter the queue with
// the membership, never in flight without it, and registration's own
// idling distribution serves claimants and senior shortfalls while
// keep-when-front stays home with no self-fill. With no anchor nothing
// enqueues and the units run the release fast path to the pot; a
// registration racing that choice is repaid by the release's own
// guarded re-check (docs/plan/pot-at-park.md §Postpone). account
// resolves lazily: only the enqueue arm consults it. Reports whether
// the work now stands registered.
func (p *Pool) returnReserved(d *Demand, account func() *Account, w uint64) bool {
	if p.anchor.Load() == nil {
		p.releaseReserved(w)
		return false
	}
	d.pool.Store(p)
	//nolint:gosec // G115: w came from a validated int weight
	p.register(d, account(), w, w)
	return true
}

// claimParked runs a returning parked body's claim: its reservation converts
// whole, or the party joins the claimant queue at the tail — behind every
// queued claimant, per the drain discipline's service order — to wait for
// its units to come home.
//
//nolint:contextcheck // background context used only for tracing
func (l *ledger) claimParked(a *Account, w uint64) *Claimant {
	l.inUse.Add(int64(w)) //nolint:gosec // G115: w came from a validated int weight
	l.mu.Lock()
	c := l.gateClaim(a, w)
	s, ok := l.stillness()
	l.mu.Unlock()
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
	// Refund the debit; the claimant re-debits when whole.
	l.inUse.Add(-int64(w)) //nolint:gosec // G115: validated int weight
	c := claimantPool.Get()
	c.account = a
	c.weight = w
	a.standing = standingClaimant
	l.claimants.PushBack(c)
	l.waitingClaimants.Add(1)
	// The registering side's arm of the race-closing pair (see release): a
	// pot deposit that loaded the guards before this registration is
	// re-derived here, under the same mutex section that published it — then
	// the recall, because this registration just parked its carried residue.
	l.sweepPot()
	l.recallToFront()
	l.refreshAnchor()
	return c
}

// awaitClaim blocks a claimant until its reservation is whole and converts
// it to in-use (claimed true; the frame is spent), the resource refuses it
// at stillness (err non-nil, terminal; the frame is spent and its balance
// already settled home — the caller must NOT depart it), or done fires
// (claimed false, err nil; the caller owns the subsequent departure). The
// completion wake means whole or refused-terminal, never arbitrate, so the
// woken retry misses only if a drain intervened between the wake and the
// retry — it then re-parks, still at its place in the claimant queue.
func (l *ledger) awaitClaim(c *Claimant, done <-chan struct{}) (claimed bool, err error) {
	for {
		ch := c.waiter.Prepare()
		if err := c.refused.get(); err != nil {
			// The refusing commit already retired the frame from the queue
			// and settled its balance; reading the verdict spends it.
			c.waiter.Finish(false)
			claimantPool.Release(c)
			return false, err
		}
		if c.account.shortfall(c.weight) == 0 {
			c.waiter.Finish(false)
			if l.finishClaim(c) {
				return true, nil
			}
			continue // a drain reopened the shortfall before the conversion
		}
		select {
		case <-ch:
			c.waiter.Finish(true)
		case <-done:
			c.waiter.Finish(false)
			return false, nil
		}
	}
}

// finishClaim retires a satisfied claimant: the reservation converts to
// in-use and the frame leaves the queue. The wholeness re-check runs under
// the mutex — a drain that reopened the shortfall after the caller's
// lock-free check sends the claimant back to its park, still at its place
// in the queue.
//
//nolint:contextcheck // background context used only for tracing
func (l *ledger) finishClaim(c *Claimant) bool {
	l.mu.Lock()
	if c.account.shortfall(c.weight) > 0 {
		l.mu.Unlock()
		return false
	}
	c.account.reserved.Add(-c.weight)
	c.account.standing = standingNone
	l.inUse.Add(int64(c.weight)) //nolint:gosec // G115: validated int weight
	l.claimants.Remove(c)
	l.waitingClaimants.Add(-1)
	l.recallToFront() // the front advanced; serve its successor
	s, ok := l.stillness()
	if trace.IsEnabled() {
		trace.Logf(context.Background(), "permits.finishClaim", "ledger=%p Claimant=%p w=%d", l, c, c.weight)
	}
	l.mu.Unlock()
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
	l.mu.Lock()
	if d != nil && l.demands.Owns(d) {
		l.demands.Remove(d)
	}
	if c != nil && l.claimants.Owns(c) {
		l.claimants.Remove(c)
		l.waitingClaimants.Add(-1)
	}
	a := accountOf(d, c)
	if a != nil && !a.closed.Load() {
		l.settle(a)
	}
	l.recallToFront()
	l.refreshAnchor()
	s, ok := l.stillness()
	l.mu.Unlock()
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

// settle routes a departed party's remaining ledger home and closes its
// account: reserved flows by the delivery order, and the close is the last
// act. mu must be held.
//
//nolint:contextcheck // background context used only for tracing
func (l *ledger) settle(a *Account) {
	if a.closed.Load() {
		panic("permits: account closed twice")
	}
	a.privatized = false
	if home := a.reserved.Swap(0); home > 0 {
		if residue := l.deliver(home); residue > 0 {
			l.resource.Release(int(residue)) //nolint:gosec // G115: bounded by the reservation balance
		}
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
	l.mu.Lock()
	if !a.closed.Load() {
		l.settle(a)
		l.recallToFront()
		l.refreshAnchor()
		s, ok = l.stillness()
	}
	l.mu.Unlock()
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
