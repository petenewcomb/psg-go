// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package permits

import (
	"fmt"
	"sync/atomic"

	"github.com/stretchr/testify/require"
)

// This file holds test-only fixtures and oracles, compiled only under `go test`.

// semaphore is the test HoldableResource: a fixed capacity and an atomic
// in-flight count (atomic so the concurrency harness can share it).
type semaphore struct {
	capacity int
	inFlight atomic.Int64
}

func (s *semaphore) TryAcquireUpTo(n int) int {
	for {
		cur := s.inFlight.Load()
		take := int64(s.capacity) - cur
		if take > int64(n) {
			take = int64(n)
		}
		if take <= 0 {
			return 0
		}
		if s.inFlight.CompareAndSwap(cur, cur+take) {
			return int(take)
		}
	}
}

func (s *semaphore) Release(n int) { s.inFlight.Add(-int64(n)) }

func (s *semaphore) CheckedOut() int { return int(s.inFlight.Load()) }

// waitingResource wraps the semaphore with a Discount that always answers
// "not now" (wait — never discount, never refuse), so every test built on
// newTestPool keeps plain blocking semantics: a proven-unservable shortfall
// parks until a capacity event. Refusing resources live in discount_test.go.
type waitingResource struct{ *semaphore }

func (waitingResource) Discount(int, int) (int, error) { return 0, nil }

// testPool wraps a Pool over the test semaphore for the oracles.
type testPool struct {
	*Pool
	sem *semaphore
}

func newTestPool(capacity int) *testPool {
	sem := &semaphore{capacity: capacity}
	return &testPool{Pool: NewPool(waitingResource{sem}), sem: sem}
}

// checkedOut is the conservation identity's left side: units the Resource
// considers out.
func (tp *testPool) checkedOut() int {
	return int(tp.sem.inFlight.Load())
}

// checkInvariants verifies the model-check targets at a quiescent point:
// the conservation identity (checked-out == Σ reserved + in-use, plus the
// caller-tracked private draws the ledger cannot see), the pot-empty
// invariant (free capacity ⇒ no unserved shortfall), entitlement by order
// (whole-or-empty reservations, placed parties within the prefix), the anchor's
// exactness (head-most unsatisfied demand or nil), and the arbitration
// order (stamped demands stand in strictly increasing stamp order).
func (tp *testPool) checkInvariants(private int) error {
	l := &tp.ledger
	l.mu.Lock()
	defer l.mu.Unlock()
	var reserved uint64
	for c := l.claimants.Front(); c != nil; c = l.claimants.Next(c) {
		reserved += c.account.reserved.Load()
	}
	for d := l.demands.Front(); d != nil; d = l.demands.Next(d) {
		reserved += d.account.reserved.Load()
	}
	inUse := l.inUse.Load()
	if inUse < 0 {
		return fmt.Errorf("in-use negative: %d", inUse)
	}
	borrowable := l.borrowable.Load()
	if borrowable < 0 {
		return fmt.Errorf("borrowable negative: %d", borrowable)
	}
	//nolint:gosec // G115: small non-negative test values
	//nolint:gosec // G115: small non-negative test values
	want := reserved + uint64(inUse) + uint64(private) + uint64(borrowable)
	if got := uint64(tp.sem.inFlight.Load()); got != want { //nolint:gosec // G115: small non-negative test values
		return fmt.Errorf(
			"conservation: checked-out=%d != Σreserved(%d)+inUse(%d)+private(%d)+borrowable(%d)",
			got, reserved, inUse, private, borrowable)
	}
	// Entitlement by order (docs/plan/order-entitlement.md): a reservation
	// is whole or empty. (Which placed parties may stand past the prefix is
	// not checked here: a held cover stands outside the order, every
	// claimant's is held, and a demand's that is not held stands past it
	// only by rule 1's exception, which a private claim, running no
	// section, leaves in place.)
	var orderErr error
	l.eachParty(func(c *Claimant, d *Demand, _ uint64) bool {
		if r, w := accountOf(d, c).reserved.Load(), partyWeight(c, d); r != 0 && r != w {
			orderErr = fmt.Errorf("partial reservation %d of %d", r, w)
		}
		return orderErr == nil
	})
	if orderErr != nil {
		return orderErr
	}
	threshold, floor := l.sentinel.Load(), l.floor.Load()
	if free := tp.sem.capacity - int(tp.sem.inFlight.Load()); free > 0 && threshold != 0 {
		return fmt.Errorf(
			"pot-empty violated: free=%d with an uncovered party standing (reserved=%d inUse=%d borrowable=%d threshold=%d)",
			free, reserved, inUse, borrowable, threshold)
	}
	// Prefix offers (docs/plan/borrowable-capital.md): at a section tail the
	// sentinel is the threshold the queues and borrowable imply, never the
	// negated mark of a crossing; the floor is the outstanding needs of the
	// parties the walk left offered — those at or before the boundary that
	// carry a hint — and the boundary stands on the last of them;
	// borrowable covers the floor and stands below the threshold; and with
	// no uncovered party nothing beyond the floor rests borrowable.
	if threshold < 0 {
		return fmt.Errorf("sentinel %d negative at a section tail", threshold)
	}
	wantThreshold, wantFloor := l.measure()
	var marks string
	var seen int64
	beyond := l.boundary == nil
	l.eachParty(func(c *Claimant, d *Demand, short uint64) bool {
		offered := !beyond && hinted(c, d)
		if samePart(l.boundary, c, d) {
			beyond = true
		}
		if short == 0 {
			return true
		}
		need := int64(short) //nolint:gosec // G115: small test weights
		covered := seen+need <= wantFloor
		seen += need
		switch {
		case covered && !offered:
			marks += fmt.Sprintf(" covered-not-offered(short=%d)", short)
		case !covered && offered:
			marks += fmt.Sprintf(" offered-past-cover(short=%d)", short)
		}
		return true
	})
	switch {
	case threshold != wantThreshold || floor != wantFloor:
		return fmt.Errorf("threshold %d floor %d, want %d and %d (borrowable=%d)%s",
			threshold, floor, wantThreshold, wantFloor, borrowable, tp.dumpParties())
	case marks != "":
		return fmt.Errorf("the boundary is off the covered prefix:%s (borrowable=%d floor=%d)", marks, borrowable, floor)
	case threshold == 0 && borrowable != floor:
		return fmt.Errorf("surplus rests borrowable: %d beyond the floor %d with no uncovered party", borrowable-floor, floor)
	}
	var wantAnchor *Demand
	for d := l.demands.Front(); d != nil; d = l.demands.Next(d) {
		if d.account.shortfall(d.w) > 0 {
			wantAnchor = d
			break
		}
	}
	if got := l.anchor.Load(); got != wantAnchor {
		return fmt.Errorf("anchor: got %p, want head-most unsatisfied %p", got, wantAnchor)
	}
	var lastStamp uint64
	for d := l.demands.Front(); d != nil; d = l.demands.Next(d) {
		if d.stamp == 0 {
			continue
		}
		if d.stamp <= lastStamp {
			return fmt.Errorf("stamp order: stamp %d queued behind stamp %d", d.stamp, lastStamp)
		}
		lastStamp = d.stamp
	}
	return nil
}

func (tp *testPool) check(t require.TestingT, private int) {
	require.NoError(t, tp.checkInvariants(private))
}

// queuedClaimants reports the current claimant-queue length under the mutex.
func (tp *testPool) queuedClaimants() int {
	l := &tp.ledger
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for c := l.claimants.Front(); c != nil; c = l.claimants.Next(c) {
		n++
	}
	return n
}

// claimConverts reports whether d's claim would convert now: its reservation
// is whole, or it was offered cover that is still its own and still there.
// The look ([Demand.Claimable]) may say more: its hint is never swept, so a
// party whose cover a claimant took still looks ready until it claims.
func (tp *testPool) claimConverts(d *Demand) bool {
	l := &tp.ledger
	l.mu.Lock()
	defer l.mu.Unlock()
	short := d.account.shortfall(d.w)
	//nolint:gosec // G115: small test weights
	return short == 0 || (d.offered.Load() && l.within(nil, d) && l.borrowable.Load() >= int64(short))
}

// dumpParties lists the parties in service order for a failure message. mu
// must be held.
func (tp *testPool) dumpParties() string {
	l := &tp.ledger
	out := fmt.Sprintf(" inUse=%d boundary=%p head=%p overtake=%d:", l.inUse.Load(), l.boundary, l.head, l.overtake.Load())
	l.eachParty(func(c *Claimant, d *Demand, short uint64) bool {
		kind, p := "d", any(d)
		if c != nil {
			kind, p = "c", c
		}
		out += fmt.Sprintf(" %s%p(w=%d r=%d short=%d hint=%v)",
			kind, p, partyWeight(c, d), accountOf(d, c).reserved.Load(), short, hinted(c, d))
		return true
	})
	return out
}
