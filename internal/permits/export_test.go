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
// invariant (free capacity ⇒ no unserved shortfall), the anchor's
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
	if free := tp.sem.capacity - int(tp.sem.inFlight.Load()); free > 0 && l.unservedShortfall() {
		return fmt.Errorf(
			"pot-empty violated: free=%d with an unserved shortfall standing (reserved=%d inUse=%d borrowable=%d sentinel=%d)",
			free, reserved, inUse, borrowable, l.sentinel.Load())
	}
	// The borrowable invariants (docs/plan/borrowable-capital.md): the
	// sentinel is the head's need; nothing rests borrowable with no head;
	// capital covering the head rests only while the head is barged (it has
	// been woken to draw it).
	if need := l.headNeed(); int64(need) != l.sentinel.Load() { //nolint:gosec // G115: small test weights
		var q string
		for c := l.claimants.Front(); c != nil; c = l.claimants.Next(c) {
			q += fmt.Sprintf(" C(w=%d short=%d)", c.weight, c.account.shortfall(c.weight))
		}
		for d := l.demands.Front(); d != nil; d = l.demands.Next(d) {
			q += fmt.Sprintf(" D(w=%d short=%d stamp=%d)", d.w, d.account.shortfall(d.w), d.stamp)
		}
		return fmt.Errorf("sentinel %d != head need %d; borrowable=%d queues:%s",
			l.sentinel.Load(), need, borrowable, q)
	} else if need == 0 && borrowable != 0 {
		return fmt.Errorf("borrowable=%d with no head standing", borrowable)
	} else if need > 0 && uint64(borrowable) >= need && l.overtake.Load() <= 0 { //nolint:gosec // G115: checked above
		return fmt.Errorf("borrowable=%d could complete the overtaken head (need %d)", borrowable, need)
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
