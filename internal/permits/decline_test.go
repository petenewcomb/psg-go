// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package permits

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDecline_EndsWhenTheOwnerAsksAgain: a joint admission declines an offer
// here because another of its ranks is short. When that rank is covered its
// owner asks here again, at a moment when the unit stands at a junior whose
// wake is in flight. The junior cannot use the unit either and forwards its
// wake: the unit must go to the senior, since with nothing in use no new
// capacity will come to end the decline.
func TestDecline_EndsWhenTheOwnerAsksAgain(t *testing.T) {
	tp := newTestPool(3)
	for range 3 {
		require.Equal(t, 1, tp.TryReserve(1))
		tp.ClaimPrivate(1) // three running bodies
	}
	join := func(w int, stamp uint64) (*Demand, *countingAttendant) {
		d, att := NewDemand(), &countingAttendant{}
		d.attendant = att
		tp.Register(d, accountPool.Get(), w, 0, stamp)
		return d, att
	}
	senior, seniorAtt := join(1, 1)
	junior, juniorAtt := join(3, 2)

	tp.Release(1)
	require.True(t, seniorAtt.last.offer, "bodies still run: the senior is offered the unit")
	offer := seniorAtt.last
	// The last bodies end, and the owner declines between the lock-free part
	// of the last release (releaseUnits: the epoch, the deposit) and its
	// section. No capacity comes after this.
	tp.inUse.Add(-2)
	tp.epoch.Add(1)
	tp.borrowable.Add(2)
	tp.overtake.Add(-2)
	offer.Forward() // the senior's other rank is short
	tp.mu.Lock()    // the last release's section
	tp.stillness(nil)
	tp.mu.Unlock()
	t.Logf("after the decline: senior declined=%v satisfied=%v; junior satisfied=%v outstanding=%v borrowable=%d",
		senior.declined(&tp.ledger), senior.Satisfied(), junior.Satisfied(), junior.wakeOutstanding, tp.borrowable.Load())
	require.True(t, senior.declined(&tp.ledger))
	require.True(t, junior.Satisfied())
	require.True(t, junior.wakeOutstanding)

	senior.Ask(seniorAtt) // its other rank is covered now
	require.False(t, senior.Claimable(), "the junior's wake is in flight")
	juniorAtt.last.Forward() // the junior's other rank is short
	assert.True(t, senior.Claimable(), "the units stay with a junior that cannot use them")
}
