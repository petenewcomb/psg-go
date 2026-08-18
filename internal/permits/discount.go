// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package permits

import (
	"context"

	"github.com/petenewcomb/streampool/internal/trace"
)

// This file is the stillness consult: the one seam where the pool asks the
// backing resource whether a proven-unservable shortfall should keep waiting
// or fail (docs/plan/pot-at-park.md; WORKING_NOTES, overdraft → Discount
// settlement 2026-08-09). Evaluation is discoverer-evaluates: every
// premises-true transition is produced inside a mutex section — a delivery
// leaving the front short, a registration's own sweep, a claim-gate miss, a
// departure, a capacity change, a front advance — so that section's tail runs
// the premises check ([ledger.stillness]) and the same goroutine consults
// after dropping the mutex. There is no evaluation lock: Discount may be
// called concurrently, and no verdict takes effect unless its premises and
// ask were still exact at commit ([ledger.commitRefusal]).

// consultSnapshot carries the stillness proof's terms from a mutex section's
// tail to the consult that runs after the section unlocks. Exactly one of
// cl/d names the front party.
type consultSnapshot struct {
	cl        *Claimant
	d         *Demand
	ask       uint64
	accounted uint64
}

// stillness runs the pool-side premises of the stillness proof at a mutex
// section's tail; mu must be held. ok reports that a consult is warranted,
// with s carrying the ask and the accounted sum. The named conditions
// (ordinals banned):
//
//   - FRONT SHORTFALL — the party at the front of the service order (front
//     claimant, else the head-most unsatisfied demand — the entry the
//     delivery order serves next, past any satisfied suspended prefix) is
//     short. Front-ness is the load-bearing qualifier and the serializer:
//     only the front can pass the conditions below, so "one evaluator"
//     needs no lock.
//   - NOTHING IN-USE — the pool atomic reads zero ("in-use", not "running":
//     the debit-first claim makes a mid-claim unit over-count, which reads as
//     motion and answers wait — the safe polarity).
//   - NO PENDING MOTION — no registered, satisfied entry stands in the
//     demand queue IN EFFECT (unsuspended). Completion is motion UNLESS
//     suspended: a satisfied unsuspended registration's owner is driving —
//     its claim is imminent or its walk is active — motion the other
//     premises cannot see, and each of its futures (claim, departure,
//     refusing commit, or the owner's suspension at its next rest) reaches
//     a mutex section here, whose tail re-evaluates. A SUSPENDED satisfied
//     entry is the opposite — patient capital of an owner whose goroutine
//     stopped being the attendance — and does not disturb stillness: the
//     drain discipline may borrow it, repaid by delivery order with a
//     fresh completion wake on each re-completion. The suspension
//     persists until the owner's attention is guaranteed (the walk's
//     pass-through, [Demand.Resume]) — a fill fires the wake but does not
//     clear it, because a delivered wake is consumed by whatever drive is
//     in flight and guarantees nothing about the owner. The premise gates
//     fund and consult alike: a terminal refusal committed while a claim
//     is pending judges a pool that is not at rest. Satisfied CLAIMANTS
//     need no such clause — a claimant is at the run boundary, so recall's
//     drains are repaid by its guaranteed conversion, run, and release.
//   - DRAINED RESERVATIONS — every reservation but the front's own is empty,
//     so the accounted sum is the asker's own balance and the footprint the
//     resource judges is the party's whole declared weight.
//   - DRY POT — a sweep just found free capacity empty. The probe is the
//     sweep: a draw that yields units delivers them instead of consulting
//     (capacity moved, so the premises broke). It runs last because it is
//     the one condition whose check has a side effect.
//
// The resource-side half — FULLY ACCOUNTED, its checked-out count equalling
// the accounted sum — belongs to [DiscountingResource.Discount].
func (l *ledger) stillness() (s consultSnapshot, ok bool) {
	l.conservationProbe() // TEMPORARY wedge-4 diagnosis; every section tail passes here
	if l.inUse.Load() != 0 {
		return s, false
	}
	for d := l.demands.Front(); d != nil; d = l.demands.Next(d) {
		if !d.suspended.Load() && d.account.shortfall(d.w) == 0 {
			if trace.IsEnabled() {
				trace.Logf(context.Background(), "permits.stillness",
					"ledger=%p motion Demand=%p w=%d", l, d, d.w)
			}
			return s, false
		}
	}
	var front *Account
	if cl := l.claimants.Front(); cl != nil {
		s.ask = cl.account.shortfall(cl.weight)
		s.cl, front = cl, cl.account
	} else if d := l.frontShortfall(); d != nil {
		// Active reassignment serves the front-most UNSATISFIED demand —
		// the same party the delivery order serves next (deliveries spill
		// past satisfied entries), so fund and delivery can never disagree
		// about who assembles. With nothing in use, no release is coming,
		// and the queued reservations are the last hiding place for
		// capacity — including the satisfied suspended prefix ahead of the
		// beneficiary: the motion premise just passed, so every standing
		// satisfied entry's owner has stopped being its attendance, and
		// its backing is patient capital fund may lend tail-ward at rest,
		// repaid by delivery order with a fresh completion wake on each
		// re-completion.
		l.fund(d)
		s.ask = d.account.shortfall(d.w)
		s.d, front = d, d.account
	}
	if s.ask == 0 {
		return consultSnapshot{}, false
	}
	if l.discountPolicy == nil {
		return consultSnapshot{}, false
	}
	for c := l.claimants.Front(); c != nil; c = l.claimants.Next(c) {
		if c.account != front && c.account.reserved.Load() != 0 {
			if trace.IsEnabled() {
				trace.Logf(context.Background(), "permits.stillness",
					"ledger=%p undrained Claimant=%p reserved=%d", l, c, c.account.reserved.Load())
			}
			return consultSnapshot{}, false
		}
	}
	for d := l.demands.Front(); d != nil; d = l.demands.Next(d) {
		if d.account != front && d.account.reserved.Load() != 0 {
			if trace.IsEnabled() {
				trace.Logf(context.Background(), "permits.stillness",
					"ledger=%p undrained Demand=%p reserved=%d", l, d, d.account.reserved.Load())
			}
			return consultSnapshot{}, false
		}
	}
	//nolint:gosec // G115: the ask is bounded by a registered weight
	if got := l.resource.TryAcquireUpTo(int(s.ask)); got > 0 {
		if residue := l.deliver(uint64(got)); residue > 0 { //nolint:gosec // G115: got is a 0..ask draw
			l.resource.Release(int(residue)) //nolint:gosec // G115: residue ≤ got
		}
		return consultSnapshot{}, false
	}
	// With every other reservation drained and nothing in use, the front's
	// own balance is the whole accounted sum Σ reserved + in-use.
	s.accounted = front.reserved.Load()
	return s, true
}

// consult runs the policy for a stillness snapshot; no lock may be held. A
// wait verdict is inert — the resource owes the eventual re-drive and is
// obligated to remember nothing. A discount verdict is not yet wired
// (docs/plan/pot-at-park.md, deferred with the discount arm) and is treated
// as wait — the defensive polarity. A refusal commits under the mutex, and
// the commit's own epilogue may surface the next doomed front, so the loop
// drains one refusal per evaluation, each on fresh numbers.
func (l *ledger) consult(s consultSnapshot, ok bool) {
	for ok {
		//nolint:gosec // G115: ask and accounted are bounded by registered weights
		discount, err := l.discountPolicy.Discount(int(s.ask), int(s.accounted))
		if err == nil {
			_ = discount // discount arm deferred: treated as wait
			return
		}
		s, ok = l.commitRefusal(s, err)
	}
}

// commitRefusal re-takes the mutex and, if the same party still stands front
// with the premises re-derived and the recomputed ask exactly the consulted
// ask, retires it refused: unlink from its queue, settle its balance home by
// the delivery order, latch the error on the frame, and fire its wake after
// unlock. The frame itself is never freed here (the frame-ownership rule):
// the owner reads the verdict — through [ledger.awaitClaim]'s refused arm or
// [Demand.Refused] — and frees it. A stale commit discards with no retry:
// the invalidating motion was itself a mutex section that owes its own
// evaluation, so inductively the last mover consults with nothing moving
// after it. The tail premises check feeds the caller's consult loop.
func (l *ledger) commitRefusal(s consultSnapshot, err error) (consultSnapshot, bool) {
	l.mu.Lock()
	re, ok := l.stillness()
	if !ok || re.cl != s.cl || re.d != s.d || re.ask != s.ask {
		next, again := l.stillnessAfter(re, ok)
		l.mu.Unlock()
		return next, again
	}
	var wake func()
	if s.cl != nil {
		l.claimants.Remove(s.cl)
		l.waitingClaimants.Add(-1)
		l.settle(s.cl.account)
		s.cl.refused.latch(err)
		wake = s.cl.waiter.Notify
	} else {
		l.demands.Remove(s.d)
		l.settle(s.d.account)
		s.d.refused.latch(err)
		s.d.pool.Store(nil)
		if a := s.d.attendant; a != nil {
			wake = a.Notify
		}
	}
	l.recallToFront()
	l.refreshAnchor()
	next, again := l.stillness()
	l.mu.Unlock()
	if wake != nil {
		wake()
	}
	return next, again
}

// stillnessAfter re-uses a just-computed stillness result as a commit's tail
// check, so a stale commit still forwards the fresh premises to the consult
// loop rather than re-deriving them a second time. mu must be held.
func (l *ledger) stillnessAfter(s consultSnapshot, ok bool) (consultSnapshot, bool) {
	return s, ok
}
