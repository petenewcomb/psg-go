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
// premises-true transition is produced inside a mutex section — a release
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
	self      *Demand // the evaluating owner's own demand, if any (see notifyCompletion)
	ask       uint64
	accounted uint64
}

// stillness runs the pool-side premises of the stillness proof at a mutex
// section's tail; mu must be held. ok reports that a consult is warranted,
// with s carrying the ask and the accounted sum. The named conditions
// (ordinals banned):
//
//   - FRONT SHORTFALL — the party at the front of the service order (front
//     claimant, else the head-most unsatisfied present demand) is short.
//     Front-ness is the load-bearing qualifier and the serializer: only
//     the front can pass the conditions below, so "one evaluator" needs
//     no lock.
//   - NOTHING IN-USE — the pool atomic reads zero ("in-use", not "running":
//     the debit-first claim makes a mid-claim unit over-count, which reads as
//     motion and answers wait — the safe polarity).
//   - NO PENDING MOTION — no registered, satisfied entry in the demand
//     queue holds an outstanding completion wake ([Demand.wakeOutstanding]).
//     A landed wake means an attempt is owed and imminent — motion the
//     other premises cannot see — and each of its settles (the claim
//     consumes the wake, its holder's [Wake.Forward] returns it) is a
//     mutex section whose tail re-evaluates. A satisfied entry without
//     one is not motion: its cover yields to the order like any other. A
//     terminal refusal committed while a claim is pending would judge a
//     pool that is not at rest. Satisfied CLAIMANTS need no such clause: a
//     claimant is at the run boundary, and its conversion, run, and release
//     are the motion.
//   - EMPTY RESERVATIONS — no reservation but the front's own is placed, so
//     the accounted sum is borrowable and the footprint the resource judges
//     is the party's whole declared weight. With the front uncovered the
//     order leaves nobody behind it placed (docs/plan/order-entitlement.md),
//     so this fails only for a satisfied party ahead of the front.
//   - DRY POT — a sweep just found free capacity empty. The probe is the
//     sweep: a draw that yields units adds them to borrowable instead of consulting
//     (capacity moved, so the premises broke). It runs last because it is
//     the one condition whose check has a side effect.
//
// The resource-side half — FULLY ACCOUNTED, its checked-out count equalling
// the accounted sum — belongs to [DiscountingResource.Discount].
func (l *ledger) stillness(self *Demand) (s consultSnapshot, ok bool) {
	l.evalOwed = false
	// The borrowable tail follows the evaluation: the walk draws borrowable
	// as its first source, so the proof judges a served head, and publish
	// then serves whatever the walk left servable and publishes the
	// sentinel (docs/plan/borrowable-capital.md).
	l.unplaceBeyond(self)
	s, ok = l.stillnessProof(self)
	l.publish(self)
	return s, ok
}

// stillnessProof is the evaluation itself; see stillness. mu must be held.
func (l *ledger) stillnessProof(self *Demand) (s consultSnapshot, ok bool) {
	l.conservationProbe() // TEMPORARY wedge-4 diagnosis; every section tail passes here
	s.self = self
	if n := l.inUse.Load(); n != 0 {
		if trace.IsEnabled() {
			trace.Logf(context.Background(), "permits.stillness", "ledger=%p in use %d", l, n)
		}
		return s, false
	}
	for d := l.demands.Front(); d != nil; d = l.demands.Next(d) {
		if d.wakeOutstanding && d.account.shortfall(d.w) == 0 {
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
		if trace.IsEnabled() {
			trace.Logf(context.Background(), "permits.stillness",
				"ledger=%p claimant front Claimant=%p Account=%p ask=%d", l, cl, cl.account, s.ask)
		}
	} else if l.demands.Front() != nil {
		// The party to judge is the front-most shortfall the walk serves:
		// a declined party ([Demand.declinedAt]) or a known-absent owner is
		// passed over (docs/plan/capital-movement.md, rule 1). The walk
		// covers by order (docs/plan/order-entitlement.md), so with the
		// front uncovered nobody behind it holds a cover.
		var d *Demand
		for e := l.demands.Front(); e != nil; e = l.demands.Next(e) {
			if e.account.shortfall(e.w) > 0 && (e == self || !e.secondTier(l)) {
				d = e
				break
			}
		}
		if d == nil {
			return consultSnapshot{}, false
		}
		// Rule 1's exception: with nothing in use, the evaluating owner is
		// placed past a present head that borrowable cannot cover, when it
		// covers the owner. Its own re-check follows this section.
		b := uint64(l.borrowable.Load()) //nolint:gosec // G115: borrowable is never negative
		if self != nil && self != d && l.demands.Owns(self) && b < d.account.shortfall(d.w) {
			if short := self.account.shortfall(self.w); short > 0 && l.drawBorrowable(self.account, short) {
				self.offered.Store(false)
				l.refreshAnchor()
				return consultSnapshot{}, false
			}
		}
		s.ask = d.account.shortfall(d.w)
		s.d, front = d, d.account
	}
	// Borrowable is the front's capital: what it still needs is its
	// shortfall less borrowable, and borrowable is accounted.
	borrowable := uint64(l.borrowable.Load()) //nolint:gosec // G115: borrowable is never negative
	s.ask -= min(s.ask, borrowable)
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
					"ledger=%p placed Claimant=%p reserved=%d", l, c, c.account.reserved.Load())
			}
			return consultSnapshot{}, false
		}
	}
	for d := l.demands.Front(); d != nil; d = l.demands.Next(d) {
		if d.account != front && d.account.reserved.Load() != 0 {
			if trace.IsEnabled() {
				trace.Logf(context.Background(), "permits.stillness",
					"ledger=%p placed Demand=%p reserved=%d", l, d, d.account.reserved.Load())
			}
			return consultSnapshot{}, false
		}
	}
	//nolint:gosec // G115: the ask is bounded by a registered weight
	if got := l.resource.TryAcquireUpTo(int(s.ask)); got > 0 {
		l.borrowable.Add(int64(got))
		return consultSnapshot{}, false
	}
	// With no other reservation placed and nothing in use, the front's own
	// reservation plus borrowable is the whole accounted sum Σ reserved +
	// borrowable + in-use.
	s.accounted = front.reserved.Load() + borrowable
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
// ask, retires it refused: unlink from its queue, settle its reservation
// home to borrowable, latch the error on the frame, and fire its wake after
// unlock. The frame itself is never freed here (the frame-ownership rule):
// the owner reads the verdict — through [ledger.awaitClaim]'s refused arm or
// [Demand.Refused] — and frees it. A stale commit discards with no retry:
// the invalidating motion was itself a mutex section that owes its own
// evaluation, so inductively the last mover consults with nothing moving
// after it. The tail premises check feeds the caller's consult loop.
func (l *ledger) commitRefusal(s consultSnapshot, err error) (consultSnapshot, bool) {
	l.lock()
	re, ok := l.stillness(s.self)
	if !ok || re.cl != s.cl || re.d != s.d || re.ask != s.ask {
		next, again := l.stillnessAfter(re, ok)
		l.unlock()
		return next, again
	}
	var wake func() bool
	if s.cl != nil {
		l.retreat(s.cl)
		l.claimants.Remove(s.cl)
		l.waitingClaimants.Add(-1)
		l.settle(s.cl.account)
		s.cl.refused.latch(err)
		wake = func() bool { return s.cl.waiter.Notify(l.newWake()) }
	} else {
		l.retreat(s.d)
		l.demands.Remove(s.d)
		s.d.gen.Add(1) // retirement: in-flight wakes for this registration go inert
		l.settle(s.d.account)
		s.d.refused.latch(err)
		s.d.pool.Store(nil)
		// The evaluating owner reads its own refusal at its re-check
		// ([Demand.Refused]); any other owner learns it by wake.
		if a := s.d.attendant; a != nil && s.d != s.self {
			wake = func() bool { return a.Notify(l.newWake()) }
		}
	}
	l.refreshAnchor()
	next, again := l.stillness(s.self)
	l.unlock()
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
