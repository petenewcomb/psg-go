// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package permits

import (
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDeferred_FreeMutexRegistersAtOnce: with the mutex free, a deferred
// registration is linked by its own call and evaluated without an owner:
// a covering placement fires its attendant.
func TestDeferred_FreeMutexRegistersAtOnce(t *testing.T) {
	tp := newTestPool(1)
	d, att := NewDemand(), &countingAttendant{}
	tp.RegisterDeferred(d, accountPool.Get(), 1, tp.TryReserve(1), 0, att, true)
	assert.True(t, d.Registered())
	tp.check(t, 0)
	assert.True(t, d.Claimable())
	require.Nil(t, tp.ClaimRegistered(d))
	tp.Release(1)
	d.Free()
	tp.check(t, 0)
}

// TestDeferred_HeldMutexDefersToTheHolder: a registration pushed while
// another goroutine holds the mutex is not seen by any section until the
// holder releases, and the release links and serves it.
func TestDeferred_HeldMutexDefersToTheHolder(t *testing.T) {
	tp := newTestPool(1)
	require.Equal(t, 1, tp.TryReserve(1)) // the unit is out privately
	tp.mu.Lock()                          // a holder's section
	d, att := NewDemand(), &countingAttendant{}
	tp.RegisterDeferred(d, accountPool.Get(), 1, 0, 0, att, true)
	assert.True(t, d.Registered(), "registered on return")
	assert.False(t, tp.demands.Owns(d), "not yet linked: the holder has the mutex")
	assert.False(t, tp.pending.Empty())
	tp.unlock()
	assert.True(t, tp.pending.Empty(), "the holder's release linked it")
	assert.True(t, tp.demands.Owns(d))
	tp.ReleaseReserved(1)
	assert.True(t, d.Claimable(), "the release covers it")
	assert.Equal(t, int64(1), att.fired.Load())
	require.Nil(t, tp.ClaimRegistered(d))
	tp.Release(1)
	d.Free()
	tp.check(t, 0)
}

// TestDeferred_EverySectionSeesPendingLinked: a section that starts while a
// registration is pending links it first, so an owner operation on the
// pending demand — here its departure — finds it registered.
func TestDeferred_EverySectionSeesPendingLinked(t *testing.T) {
	tp := newTestPool(1)
	require.Equal(t, 1, tp.TryReserve(1))
	tp.mu.Lock()
	d, att := NewDemand(), &countingAttendant{}
	a := accountPool.Get()
	tp.RegisterDeferred(d, a, 1, 0, 0, att, true)
	tp.mu.Unlock() // released without the helper: the list stays pending
	require.False(t, tp.pending.Empty())
	tp.Depart(d, nil)
	assert.True(t, tp.pending.Empty())
	assert.False(t, d.Registered())
	assert.True(t, a.Closed())
	d.Free()
	tp.ReleaseReserved(1)
	tp.check(t, 0)
}

// TestDeferred_PushedOrderIsKept: pending registrations are linked in the
// order they were pushed.
func TestDeferred_PushedOrderIsKept(t *testing.T) {
	tp := newTestPool(3)
	require.Equal(t, 3, tp.TryReserve(3))
	tp.mu.Lock()
	ds := make([]*Demand, 3)
	for i := range ds {
		ds[i] = NewDemand()
		tp.RegisterDeferred(ds[i], accountPool.Get(), 1, 0, 0, &countingAttendant{}, true)
	}
	tp.unlock()
	i := 0
	for d := tp.demands.Front(); d != nil; d = tp.demands.Next(d) {
		assert.Same(t, ds[i], d)
		i++
	}
	for _, d := range ds {
		tp.Depart(d, nil)
		d.Free()
	}
	tp.ReleaseReserved(3)
	tp.check(t, 0)
}

// TestDeferred_Hammer: many goroutines register deferred, claim, and
// release against a small pool while others hold the mutex briefly; every
// party runs and the pool ends conserved.
func TestDeferred_Hammer(t *testing.T) {
	tp := newTestPool(2)
	const workers, each = 8, 300
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for range each {
				w := 1
				drawn := tp.TryReserve(w)
				if drawn == w {
					tp.ClaimPrivate(w)
					tp.Release(w)
					continue
				}
				d := NewDemand()
				tp.RegisterDeferred(d, accountPool.Get(), w, drawn, 0, &countingAttendant{}, true)
				if c := tp.ClaimRegistered(d); c != nil {
					claimed, err := tp.AwaitClaim(c, nil)
					require.NoError(t, err)
					require.True(t, claimed)
				}
				tp.Release(w)
				d.Free()
			}
		})
	}
	wg.Wait()
	tp.check(t, 0)
}
