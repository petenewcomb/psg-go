// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package permits

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// An owner registers and is covered while it runs, a second party registers
// short behind it, and the owner then arms an attendant that says it is
// absent from now on. The second party must get the cover: no later event
// comes to evaluate the pool.
func TestLedger_CoverOfAnOwnerThatLeavesGoesOn(t *testing.T) {
	tp := newTestPool(3)
	s := NewDemand()
	tp.Register(s, accountPool.Get(), 2, tp.TryReserve(2), 1)
	require.Zero(t, s.account.shortfall(2))
	r := NewDemand()
	att := &countingAttendant{}
	r.SetAttendant(att)
	tp.Register(r, accountPool.Get(), 2, tp.TryReserve(2), 2)
	require.NotZero(t, r.account.shortfall(2))

	s.SetAttendant(&countingAttendant{absent: true, deaf: true})
	require.Zero(t, r.account.shortfall(2), "the absent owner's cover goes to the party that can use it")
	require.EqualValues(t, 1, att.fired.Load())
}
