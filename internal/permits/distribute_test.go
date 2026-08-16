// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package permits

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDistribute_ClaimantsBeforeDemands(t *testing.T) {
	chk := require.New(t)
	l, _ := newLedger(4)

	// A claimant short by one stands ahead of a demand short by two.
	chk.Equal(uint64(4), l.tryReserve(4))
	l.inUse.Add(1)
	hc := accountPool.Get()
	dc := NewDemand()
	l.register(dc, hc, 2, 1, 0)
	c := l.claimRegistered(dc)
	chk.NotNil(c)
	d, att := registerDemand(l, 2)

	// A registrant arrives carrying two units; its registration pushes
	// them in service order — the claimant first, the demand next.
	r := NewDemand()
	rAcct := accountPool.Get()
	l.register(r, rAcct, 3, 2, 0)
	chk.Equal(uint64(2), hc.reserved.Load(), "the claimant is served first")
	chk.Equal(uint64(1), d.account.reserved.Load(), "the demand gets the remainder")
	chk.Equal(int64(0), att.fired.Load())
	chk.Equal(uint64(0), rAcct.reserved.Load())
	chk.Same(d, l.anchor.Load(), "the head-most unsatisfied demand anchors")
}

// TestDistribute_RegistrationPushesThePartialDraw pins the same-pool
// trigger: registering with units already acquired distributes them to the
// queue's standing shortfalls in the same mutex section — plain drain, the
// registrant being a queue member made whole by delivery order — so the
// front-loaded shape is repaired at the moment it would break. A whole
// carried draw is also the below-prefix conversion's shape
// (docs/plan/pot-at-park.md §Postpone): a converted satisfied entry
// surrenders to standing shortfalls at the moment it registers.
func TestDistribute_RegistrationPushesThePartialDraw(t *testing.T) {
	chk := require.New(t)
	l, _ := newLedger(4)

	chk.Equal(uint64(4), l.tryReserve(4))
	l.inUse.Add(2)
	senior, satt := registerDemand(l, 2)

	// The racing arrival's draw predates the senior's registration (the
	// pot's first-claim rule gates any later draw); its registration
	// carries the draw in and the push hands it forward.
	r := NewDemand()
	rAtt := &countingAttendant{}
	r.attendant = rAtt
	rAcct := accountPool.Get()
	l.register(r, rAcct, 2, 2, 0)

	chk.Equal(uint64(2), senior.account.reserved.Load())
	chk.Equal(int64(1), satt.fired.Load(), "the senior's completion fires from the push")
	chk.Equal(uint64(0), rAcct.reserved.Load(), "the registrant pushed its whole draw")
	chk.Same(r, l.anchor.Load(), "the shape is front-loaded again")
}

func TestDistribute_ResidueStaysHome(t *testing.T) {
	chk := require.New(t)
	l, sem := newLedger(4)

	chk.Equal(uint64(4), l.tryReserve(4))
	l.inUse.Add(1)
	d, att := registerDemand(l, 1)

	// The registrant carries three toward a weight of four: the push
	// serves the standing shortfall and the remainder stays home in its
	// own reservation — a ledger transfer, never a pot touch.
	before := checkedOut(sem)
	r := NewDemand()
	rAcct := accountPool.Get()
	l.register(r, rAcct, 4, 3, 0)
	chk.Equal(uint64(1), d.account.reserved.Load())
	chk.Equal(int64(1), att.fired.Load())
	chk.Equal(uint64(2), rAcct.reserved.Load(), "the remainder stays home")
	chk.Equal(before, checkedOut(sem), "distribution never touches the pot")
	chk.Same(r, l.anchor.Load())
}
