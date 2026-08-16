// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package permits

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// countingAttendant records completion wakes for a registered demand.
type countingAttendant struct{ fired atomic.Int64 }

func (a *countingAttendant) Notify() { a.fired.Add(1) }

// newLedger builds a ledger over the test semaphore (export_test.go).
func newLedger(capacity int) (*ledger, *semaphore) {
	sem := &semaphore{capacity: capacity}
	return &ledger{resource: sem}, sem
}

// registerDemand is the test-side arrival that missed: draw what the pot
// offers, then register with a fresh account.
func registerDemand(l *ledger, w uint64) (*Demand, *countingAttendant) {
	d := NewDemand()
	att := &countingAttendant{}
	d.attendant = att
	drawn := l.tryReserve(w)
	l.register(d, accountPool.Get(), w, drawn, 0)
	return d, att
}

// checkedOut is the conservation identity's left side: units the Resource
// considers out.
func checkedOut(sem *semaphore) uint64 {
	return uint64(sem.inFlight.Load()) //nolint:gosec // test capacities are small
}

// dumpLedger reports the full money state at a stall, from the stalled
// claimant's point of view.
func dumpLedger(t *testing.T, l *ledger, sem *semaphore, stuck *Claimant) {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	t.Errorf("claim stalled: weight=%d reserved=%d", stuck.weight, stuck.account.reserved.Load())
	t.Errorf("pool: checkedOut=%d capacity=%d inUse=%d waitingClaimants=%d anchor=%p",
		sem.inFlight.Load(), sem.capacity, l.inUse.Load(), l.waitingClaimants.Load(), l.anchor.Load())
	i := 0
	for c := l.claimants.Front(); c != nil; c = l.claimants.Next(c) {
		t.Errorf("claimant[%d]: weight=%d reserved=%d stuck=%v", i, c.weight, c.account.reserved.Load(), c == stuck)
		i++
	}
	i = 0
	for d := l.demands.Front(); d != nil; d = l.demands.Next(d) {
		t.Errorf("demand[%d]: w=%d reserved=%d", i, d.w, d.account.reserved.Load())
		i++
	}
}

// ledgerHeld is the identity's right side: every reservation plus in-use.
func ledgerHeld(l *ledger) uint64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	sum := uint64(l.inUse.Load()) //nolint:gosec // test capacities are small
	for c := l.claimants.Front(); c != nil; c = l.claimants.Next(c) {
		sum += c.account.reserved.Load()
	}
	for d := l.demands.Front(); d != nil; d = l.demands.Next(d) {
		sum += d.account.reserved.Load()
	}
	return sum
}

func TestLedger_HappyPathStaysPrivate(t *testing.T) {
	l, sem := newLedger(4)

	drawn := l.tryReserve(3)
	require.Equal(t, uint64(3), drawn)
	l.claimPrivate(3)
	assert.Equal(t, int64(3), l.inUse.Load())

	l.release(3)
	assert.Equal(t, int64(0), l.inUse.Load())
	assert.Equal(t, uint64(0), checkedOut(sem))
	assert.Nil(t, l.anchor.Load())
}

func TestLedger_PartialDrawBecomesStartingBalance(t *testing.T) {
	l, sem := newLedger(5)

	// A consumes the pot.
	require.Equal(t, uint64(5), l.tryReserve(5))
	l.claimPrivate(5)

	// B arrives heavier than anything free: draws nothing, registers, and
	// becomes the anchor.
	d, att := registerDemand(l, 3)
	require.NotNil(t, l.anchor.Load())
	assert.Same(t, d, l.anchor.Load())

	// A's release delivers into B's reservation first; only the residue
	// reaches the pot. B's attendant fires exactly once, when the
	// reservation completes.
	l.release(5)
	assert.Equal(t, uint64(3), d.account.reserved.Load())
	assert.Equal(t, int64(1), att.fired.Load())
	assert.Nil(t, l.anchor.Load(), "satisfied demand no longer anchors")
	assert.Equal(t, uint64(3), checkedOut(sem), "pot got the residue")

	// Claim-only retirement: the satisfied entry leaves at its claim.
	require.Nil(t, l.claimRegistered(d))
	assert.Equal(t, int64(3), l.inUse.Load())
	assert.Equal(t, uint64(0), d.account.reserved.Load())
}

func TestLedger_SpillPastSatisfiedEntries(t *testing.T) {
	l, _ := newLedger(4)

	require.Equal(t, uint64(4), l.tryReserve(4))
	l.claimPrivate(4)

	b, attB := registerDemand(l, 2)
	c, attC := registerDemand(l, 3)

	// Two units satisfy B; spill continues into C on the next release even
	// though B (satisfied, unclaimed) still queues ahead of it. While the
	// original holder still runs, B's units are protected — a release is
	// coming, so the drain discipline leaves seniors whole.
	l.release(2)
	assert.Equal(t, int64(1), attB.fired.Load())
	assert.Equal(t, uint64(0), c.account.reserved.Load())
	assert.Same(t, c, l.anchor.Load(), "anchor advances past the satisfied front")
	assert.Equal(t, uint64(2), b.account.reserved.Load(), "seniors stay whole while anything runs")

	// The idling release delivers into the anchor and then, with nothing
	// left in use, the epilogue's last-resort drain completes it from the
	// satisfied senior — the queued balance is the last hiding place for
	// capacity once no release is coming.
	l.release(2)
	assert.Equal(t, uint64(3), c.account.reserved.Load(), "delivery plus the last-resort drain complete the anchor")
	assert.Equal(t, int64(1), attC.fired.Load(), "the completing drain fires the one wake")
	assert.Equal(t, uint64(1), b.account.reserved.Load(), "the drain takes only the shortfall")
}

func TestLedger_BarrierGatesArrivalsWhileShortfallStands(t *testing.T) {
	l, _ := newLedger(3)

	require.Equal(t, uint64(3), l.tryReserve(3))
	l.claimPrivate(3)
	registerDemand(l, 2)

	// Pot empty, anchor set: a fresh arrival draws nothing.
	assert.Equal(t, uint64(0), l.tryReserve(1))

	// Satisfy the queue; the pot holds the residue and the barrier lifts:
	// a fresh arrival takes from the pot and jumps nobody.
	l.release(3)
	assert.Nil(t, l.anchor.Load())
	assert.Equal(t, uint64(1), l.tryReserve(1))
}

func TestLedger_ClaimMissBecomesClaimantServedBeforeDemands(t *testing.T) {
	l, _ := newLedger(4)

	require.Equal(t, uint64(4), l.tryReserve(4))
	l.claimPrivate(4)

	// B registers and gets a partial fill, then claims before completion:
	// the miss retires the demand and registers the claimant in one section.
	b, _ := registerDemand(l, 3)
	l.release(2)
	require.Equal(t, uint64(2), b.account.reserved.Load())
	cl := l.claimRegistered(b)
	require.NotNil(t, cl)
	assert.Equal(t, int64(1), l.waitingClaimants.Load())
	assert.Equal(t, int64(2), l.inUse.Load(), "missed claim refunds its debit; the original holder's units remain")

	// C registers behind; the next release repays the claimant first even
	// though C's demand also stands short.
	c, attC := registerDemand(l, 2)

	claimDone := make(chan bool, 1)
	go func() {
		claimed, _ := l.awaitClaim(cl, nil)
		claimDone <- claimed
	}()

	l.release(1)
	assert.True(t, <-claimDone, "completion wake resolves the claim")
	assert.Equal(t, int64(4), l.inUse.Load(), "claimant's 3 plus the original holder's remaining 1")
	assert.Equal(t, int64(0), l.waitingClaimants.Load())
	assert.Equal(t, uint64(0), c.account.reserved.Load(), "claimant outranked the demand")
	assert.Equal(t, int64(0), attC.fired.Load())

	// The remaining release satisfies C normally.
	l.release(1)
	l.release(3) // the claimant's own weight coming home later
	assert.Equal(t, int64(1), attC.fired.Load())
	require.Nil(t, l.claimRegistered(c))
}

// TestLedger_StampedPlacementPreservesSlots pins the arbitration placement
// rule: a stamped registration joins the queue's stamped occupants in stamp
// order by taking the slot of the frontmost greater-stamp occupant, each
// greater occupant shifting back one stamped slot and the largest into a
// fresh tail slot — while unstamped occupants keep their positions.
func TestLedger_StampedPlacementPreservesSlots(t *testing.T) {
	chk := require.New(t)
	l, _ := newLedger(0) // dry pot: every arrival registers fully short

	late := NextStamp() // oldest stamp, arriving last
	mid := NextStamp()
	newest := NextStamp()

	register := func(w uint64, stamp uint64) *Demand {
		d := NewDemand()
		l.register(d, accountPool.Get(), w, 0, stamp)
		return d
	}
	u0 := register(1, 0)
	g1 := register(1, mid)
	u1 := register(1, 0)
	g2 := register(1, newest) // newest stamp: zero shifts, plain tail append
	n := register(1, late)    // oldest stamp: takes g1's slot, bumps g1 and g2

	var got []*Demand
	l.mu.Lock()
	for d := l.demands.Front(); d != nil; d = l.demands.Next(d) {
		got = append(got, d)
	}
	l.mu.Unlock()
	chk.Equal([]*Demand{u0, n, u1, g1, g2}, got)
	chk.Same(u0, l.anchor.Load(), "the front-most shortfall still anchors")
}

func TestLedger_AbortedClaimDeparts(t *testing.T) {
	l, sem := newLedger(2)

	require.Equal(t, uint64(2), l.tryReserve(2))
	l.claimPrivate(2)

	b, _ := registerDemand(l, 2)
	l.release(1)
	cl := l.claimRegistered(b)
	require.NotNil(t, cl)

	done := make(chan struct{})
	claimDone := make(chan bool, 1)
	go func() {
		claimed, _ := l.awaitClaim(cl, done)
		claimDone <- claimed
	}()
	close(done)
	assert.False(t, <-claimDone)

	// Departure homes the partial unit and clears the gate accounting.
	l.depart(b, cl)
	assert.Equal(t, int64(0), l.waitingClaimants.Load())
	assert.Equal(t, uint64(1), checkedOut(sem), "only the running unit stays out")
	l.release(1)
	assert.Equal(t, uint64(0), checkedOut(sem))
}

func TestLedger_DepartedDemandFundsSuccessors(t *testing.T) {
	l, _ := newLedger(2)

	require.Equal(t, uint64(2), l.tryReserve(2))
	l.claimPrivate(2)

	b, _ := registerDemand(l, 2)
	c, attC := registerDemand(l, 2)
	l.release(2)
	// The idling release's epilogue already drained the satisfied front
	// for the anchor (the last-resort arm: nothing runs, so no release is
	// coming); B stands short again, made whole next by delivery order.
	require.Equal(t, uint64(2), c.account.reserved.Load())
	assert.Equal(t, int64(1), attC.fired.Load())

	// B walks away: its departure settles nothing (already drained), and
	// the queue simply forgets it.
	l.depart(b, nil)
	assert.Equal(t, uint64(2), c.account.reserved.Load())
	assert.Nil(t, l.anchor.Load())
}

// TestLedger_ParkAndReturn pins the pot-at-park lifecycle
// (docs/plan/pot-at-park.md): a park is an ordinary release, an arrival
// takes the potted units through the happy path unregistered, and the
// returning body queues as a claimant repaid front-first by anyone's
// release.
func TestLedger_ParkAndReturn(t *testing.T) {
	l, sem := newLedger(3)

	// A body runs holding the whole pot, then parks: release pots the
	// units — the quiet case is the lock-free fast path, and the parked
	// body holds nothing.
	require.Equal(t, uint64(3), l.tryReserve(3))
	l.claimPrivate(3)
	l.release(3)
	assert.Equal(t, uint64(0), checkedOut(sem), "the park potted everything")

	// An arrival takes two of the potted units through the happy path —
	// no registration, no queue, no lock.
	require.Equal(t, uint64(2), l.tryReserve(2))
	l.claimPrivate(2)

	// The returning body draws what the pot still offers, carries it as
	// its starting balance, and joins the claimant queue for the rest —
	// at the tail, behind every queued claimant, ahead of every demand.
	ret := accountPool.Get()
	drawn := l.tryReserve(3)
	assert.Equal(t, uint64(1), drawn)
	ret.reserved.Add(drawn)
	cl := l.claimParked(ret, 3)
	require.NotNil(t, cl)

	// The arrival's completion repays the front claimant: delivery fills
	// the shortfall and the completion wake resolves the return-claim.
	claimDone := make(chan bool, 1)
	go func() {
		claimed, _ := l.awaitClaim(cl, nil)
		claimDone <- claimed
	}()
	l.release(2)
	assert.True(t, <-claimDone)
	assert.Equal(t, int64(3), l.inUse.Load())

	l.release(3)
	assert.Equal(t, uint64(0), checkedOut(sem))
}

func TestLedger_SettleExitedRoutesReservedHome(t *testing.T) {
	l, sem := newLedger(3)

	// A departing party's account still holds three; B registers short.
	require.Equal(t, uint64(3), l.tryReserve(3))
	departing := accountPool.Get()
	departing.reserved.Add(3)
	b, attB := registerDemand(l, 2)

	// The exit settles: the units flow by the delivery order — B's
	// shortfall first, the residue home to the pot — and the account
	// closes.
	l.settleExited(departing)
	assert.True(t, departing.Closed())
	assert.Equal(t, uint64(0), departing.reserved.Load())
	assert.Equal(t, uint64(2), b.account.reserved.Load())
	assert.Equal(t, int64(1), attB.fired.Load())
	assert.Equal(t, uint64(2), checkedOut(sem), "residue reached the pot")
}

func TestLedger_SettleExitedEmptyAndIdempotent(t *testing.T) {
	l, _ := newLedger(2)

	// The common exit shape: an empty account just closes.
	a := accountPool.Get()
	l.settleExited(a)
	assert.True(t, a.Closed())

	// An account already settled by departure is terminally zero: no-op.
	l.settleExited(a)
	assert.True(t, a.Closed())
	accountPool.Release(a)
}

// TestLedger_ConservationUnderConcurrency hammers arrivals, claims, releases
// and departures from many goroutines and asserts the conservation identity
// (checked-out == Σ reserved + in-use) and the pot-empty invariant at
// quiescence.
func TestLedger_ConservationUnderConcurrency(t *testing.T) {
	l, sem := newLedger(8)

	const workers = 8
	const rounds = 300
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func(seed int) {
			defer wg.Done()
			for r := range rounds {
				w := uint64(1 + (seed+r)%3) //nolint:gosec // G115: small positive test weights
				drawn := l.tryReserve(w)
				if drawn == w {
					l.claimPrivate(w)
					l.release(w)
					continue
				}
				// Short draw: register, carrying it as the starting balance.
				d := NewDemand()
				att := &countingAttendant{}
				d.attendant = att
				l.register(d, accountPool.Get(), w, drawn, 0)
				if cl := l.claimRegistered(d); cl != nil {
					if r%7 == 0 {
						done := make(chan struct{})
						close(done)
						if claimed, _ := l.awaitClaim(cl, done); !claimed {
							l.depart(d, cl)
							continue
						}
					} else {
						// A stall here is the bug under investigation: dump
						// the ledger's terminal state instead of hanging.
						stall := make(chan struct{})
						tm := time.AfterFunc(20*time.Second, func() { close(stall) })
						claimed, _ := l.awaitClaim(cl, stall)
						tm.Stop()
						if !claimed {
							dumpLedger(t, l, sem, cl)
							l.depart(d, cl)
							continue
						}
					}
				}
				l.release(w)
			}
		}(i)
	}
	wg.Wait()

	assert.Equal(t, int64(0), l.inUse.Load())
	assert.Equal(t, int64(0), l.waitingClaimants.Load())
	assert.Equal(t, uint64(0), ledgerHeld(l))
	assert.Equal(t, uint64(0), checkedOut(sem), "all capacity home at quiescence")
	l.mu.Lock()
	assert.False(t, l.unservedShortfall())
	l.mu.Unlock()
}
