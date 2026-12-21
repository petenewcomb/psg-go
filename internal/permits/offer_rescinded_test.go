// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package permits

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestOffer_ARescindedOfferIsNotHeldForTheNextCover: an owner is offered a unit, finds it
// taken by a returning parked body, and forwards its wake. Then the owner is absent for a
// while, so a unit that comes back is offered to the party behind it. When the owner is
// present again its party stands at the front, covered by that unit, and the owner must be
// told: its last wake was for a cover that is gone.
func TestOffer_ARescindedOfferIsNotHeldForTheNextCover(t *testing.T) {
	tp := newTestPool(4)
	for range 4 {
		require.Equal(t, 1, tp.TryReserve(1))
		tp.ClaimPrivate(1) // four running bodies
	}
	// One of them parks and will return; its unit goes to a new body.
	parked := accountPool.Get()
	parked.pool = tp.Pool
	tp.Release(1)
	require.Equal(t, 1, tp.TryReserve(1))
	tp.ClaimPrivate(1)

	front, frontAtt := registerDemandAt(tp, 1)
	_, behindAtt := registerDemandAt(tp, 1)

	tp.Release(1)
	require.Equal(t, int64(1), frontAtt.landed.Load())
	require.True(t, frontAtt.last.offer, "bodies still run: the front is offered the unit")

	// The parked body returns and takes the unit; the owner looks and finds nothing.
	require.Nil(t, tp.ClaimParked(parked, 1, 0))
	require.False(t, front.Claimable())
	front.Ask(frontAtt)
	require.False(t, front.Claimable())
	frontAtt.last.Forward()

	// The owner's only pump runs a body, and a unit comes back: the party behind is offered it.
	frontAtt.absent = true
	tp.ResponsivenessChanged()
	tp.Release(1)
	require.Equal(t, int64(1), behindAtt.landed.Load())
	require.Equal(t, int64(1), frontAtt.landed.Load())

	// The pump returns.
	frontAtt.absent = false
	tp.ResponsivenessChanged()
	assert.Equal(t, int64(2), frontAtt.landed.Load(), "the front is covered and was not told")
	assert.True(t, frontAtt.last.offer)
}
