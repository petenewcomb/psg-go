// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package permits

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestLedger_SaturatedPastOneUncovered pins the saturation measure: one
// uncovered party keeps the pool busy, a second is backlog; a covered party
// counts for nothing.
func TestLedger_SaturatedPastOneUncovered(t *testing.T) {
	l, _ := newLedger(1)
	require.Equal(t, uint64(1), l.tryReserve(1))
	l.claimPrivate(1)

	d1, att1 := registerDemand(l, 1)
	assert.False(t, l.saturated.Load(), "one uncovered party")
	d2, _ := registerDemand(l, 1)
	assert.True(t, l.saturated.Load(), "a second uncovered party")
	registerDemand(l, 1)
	assert.True(t, l.saturated.Load())

	l.release(1) // covers and offers d1
	require.Equal(t, int64(1), att1.fired.Load())
	assert.True(t, l.saturated.Load(), "d1 covered; d2 and d3 still uncovered")

	l.depart(d2, nil)
	assert.False(t, l.saturated.Load(), "d1 covered, d3 the only uncovered party")
	require.Nil(t, l.claimRegistered(d1))
}

// TestLedger_SaturatedCountsClaimants pins that a short claimant is a
// waiting party: a parked body returning to a pool with no capital stands
// uncovered like a demand.
func TestLedger_SaturatedCountsClaimants(t *testing.T) {
	l, _ := newLedger(1)
	require.Equal(t, uint64(1), l.tryReserve(1))
	l.claimPrivate(1)

	c := l.claimParked(accountPool.Get(), 1)
	require.NotNil(t, c, "no capital: the return waits as a claimant")
	assert.False(t, l.saturated.Load(), "one uncovered party")
	registerDemand(l, 1)
	assert.True(t, l.saturated.Load(), "a claimant and a demand stand uncovered")
}

// TestLedger_SaturationWaitersWokenOnClear pins the wake: the section that
// clears saturation wakes one registered waiter.
func TestLedger_SaturationWaitersWokenOnClear(t *testing.T) {
	l, _ := newLedger(1)
	require.Equal(t, uint64(1), l.tryReserve(1))
	l.claimPrivate(1)
	registerDemand(l, 1)
	d2, _ := registerDemand(l, 1)
	require.True(t, l.saturated.Load())

	woken := make(chan bool, 1)
	parked := make(chan struct{})
	go func() {
		_, received := l.saturationWaiters.WaitFunc(
			func() bool { close(parked); return l.saturated.Load() },
			func(ch <-chan Wake) (Wake, bool) {
				select {
				case n := <-ch:
					return n, true
				case <-time.After(5 * time.Second):
					return Wake{}, false
				}
			})
		woken <- received
	}()
	<-parked
	l.mu.Lock()
	l.refreshAnchor() // a section that changes nothing wakes nobody
	l.mu.Unlock()
	select {
	case <-woken:
		t.Fatal("woken while still saturated")
	case <-time.After(50 * time.Millisecond):
	}
	l.depart(d2, nil)
	assert.True(t, <-woken, "the clearing section wakes the waiter")
}

// TestLedger_SaturatedIgnoresAbsentOwners pins that only present parties
// count: an uncovered demand whose owner is absent waits for its owner, not
// for the pool.
func TestLedger_SaturatedIgnoresAbsentOwners(t *testing.T) {
	l, _ := newLedger(1)
	require.Equal(t, uint64(1), l.tryReserve(1))
	l.claimPrivate(1)

	registerDemand(l, 1)
	_, att2 := registerDemand(l, 1)
	require.True(t, l.saturated.Load(), "two present uncovered parties")

	att2.absent = true
	l.mu.Lock()
	l.refreshAnchor()
	l.mu.Unlock()
	assert.False(t, l.saturated.Load(), "the second's owner is absent: one present uncovered party")

	_, att3 := registerDemand(l, 1)
	assert.True(t, l.saturated.Load(), "a third, present, makes two present again")
	att3.absent = true
	l.mu.Lock()
	l.refreshAnchor()
	l.mu.Unlock()
	assert.False(t, l.saturated.Load())
}
