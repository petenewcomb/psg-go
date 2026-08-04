// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package permits

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestDistribute_UnqueuedHolderServesStandingShortfalls is the wedge's
// hostile orderings at ledger level: a demand registers and walks before
// its credit exists, so the pull side finds nothing; the credit-creating
// transition then pushes. Both orderings — a body parking, an admission
// registering elsewhere while holding units here — are this same op at
// this pool.
func TestDistribute_UnqueuedHolderServesStandingShortfalls(t *testing.T) {
	chk := require.New(t)
	l, _ := newLedger(4)

	chk.Equal(uint64(4), l.tryReserve(4))
	holder := accountPool.Get()
	holder.reserved.Add(3)
	l.inUse.Add(1)

	d1, att1 := registerDemand(l, 2)
	d2, att2 := registerDemand(l, 2)

	// The pull side: nothing is discoverable yet.
	l.mu.Lock()
	l.borrowFor(d1)
	l.mu.Unlock()
	chk.Equal(uint64(0), d1.account.reserved.Load())
	chk.Equal(int64(0), att1.fired.Load())

	// The push side serves front first — the senior made whole (its
	// completion fires), the junior taking the remainder — with the
	// receivable recorded on the unqueued holder.
	l.mu.Lock()
	l.distribute(holder, nil)
	l.mu.Unlock()
	chk.Equal(uint64(2), d1.account.reserved.Load())
	chk.Equal(int64(1), att1.fired.Load())
	chk.Equal(uint64(1), d2.account.reserved.Load())
	chk.Equal(int64(0), att2.fired.Load(), "an incomplete fill fires nothing")
	chk.Equal(uint64(0), holder.reserved.Load())
	chk.Equal(uint64(3), holder.lent)
	chk.Equal(int64(3), l.loansOutstanding.Load())
	chk.Same(d2, l.anchor.Load())
}

func TestDistribute_ClaimantsBeforeDemands(t *testing.T) {
	chk := require.New(t)
	l, _ := newLedger(4)

	// A claimant short by one stands ahead of a demand short by two.
	chk.Equal(uint64(4), l.tryReserve(4))
	holder := accountPool.Get()
	holder.reserved.Add(2)
	l.inUse.Add(1)
	hc := accountPool.Get()
	dc := NewDemand()
	l.register(dc, hc, 2, 1)
	c := l.claimRegistered(dc)
	chk.NotNil(c)
	d, att := registerDemand(l, 2)

	l.mu.Lock()
	l.distribute(holder, nil)
	l.mu.Unlock()
	chk.Equal(uint64(2), hc.reserved.Load(), "the claimant is served first")
	chk.Equal(uint64(1), d.account.reserved.Load(), "the demand gets the remainder")
	chk.Equal(int64(0), att.fired.Load())
	chk.Equal(uint64(2), holder.lent)
}

// TestDistribute_RegistrationPushesThePartialDraw pins the same-pool
// trigger: registering with units already acquired distributes them to the
// queue's standing shortfalls in the same mutex section — plain drain, the
// registrant being a queue member made whole by delivery order — so the
// front-loaded shape is repaired at the moment it would break.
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
	l.register(r, rAcct, 2, 2)

	chk.Equal(uint64(2), senior.account.reserved.Load())
	chk.Equal(int64(1), satt.fired.Load(), "the senior's completion fires from the push")
	chk.Equal(uint64(0), rAcct.reserved.Load(), "the registrant pushed its whole draw")
	chk.Equal(uint64(0), rAcct.lent, "a queued distributor records no receivable")
	chk.Equal(int64(0), l.loansOutstanding.Load())
	chk.Same(r, l.anchor.Load(), "the shape is front-loaded again")
}

func TestDistribute_BoundStandingConsistencyPanics(t *testing.T) {
	chk := require.New(t)
	l, _ := newLedger(2)

	chk.Equal(uint64(2), l.tryReserve(2))
	queued, _ := registerDemand(l, 1)
	parked := accountPool.Get()
	parked.reserved.Add(2)

	l.mu.Lock()
	defer l.mu.Unlock()
	chk.PanicsWithValue("permits: distribute bound disagrees with the distributor's standing",
		func() { l.distribute(queued.account, nil) })
	chk.PanicsWithValue("permits: distribute bound disagrees with the distributor's standing",
		func() { l.distribute(parked, queued) })
}

func TestDistribute_ResidueStaysHome(t *testing.T) {
	chk := require.New(t)
	l, sem := newLedger(4)

	chk.Equal(uint64(4), l.tryReserve(4))
	holder := accountPool.Get()
	holder.reserved.Add(3)
	l.inUse.Add(1)
	d, att := registerDemand(l, 1)

	before := checkedOut(sem)
	l.mu.Lock()
	l.distribute(holder, nil)
	l.mu.Unlock()
	chk.Equal(uint64(1), d.account.reserved.Load())
	chk.Equal(int64(1), att.fired.Load())
	chk.Equal(uint64(2), holder.reserved.Load(), "the remainder stays home")
	chk.Equal(before, checkedOut(sem), "lending never touches the pot")
	chk.Equal(uint64(1), holder.lent)
}
