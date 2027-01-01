// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package permits

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestOrder_AbsentSeniorYieldsToPresentJunior pins second tier as order
// (docs/plan/order-entitlement.md): a senior whose owner is known absent
// stands behind the present parties, so a present junior is covered first.
// The junior's cover, once its wake lands, is held: when the senior's owner
// returns it stands ahead again, and it is covered when the junior's claim
// has run and released.
func TestOrder_AbsentSeniorYieldsToPresentJunior(t *testing.T) {
	chk := require.New(t)
	tp := newTestPool(1)

	chk.Equal(1, tp.TryReserve(1))
	head := NewDemand()
	headAtt := &countingAttendant{absent: true}
	head.attendant = headAtt
	tp.Register(head, accountPool.Get(), 1, 0, 0)
	ben := NewDemand()
	benAtt := &countingAttendant{}
	ben.attendant = benAtt
	tp.Register(ben, accountPool.Get(), 1, 0, 0)

	tp.ReleaseReserved(1)
	chk.Equal(uint64(1), ben.account.reserved.Load(), "the present junior is covered first")
	chk.Equal(int64(1), benAtt.fired.Load())
	chk.True(ben.wakeOutstanding)
	chk.Zero(headAtt.fired.Load())

	// The head's owner returns and re-presents: the junior's cover is held,
	// its wake landed.
	headAtt.absent = false
	head.SetAttendant(headAtt)
	chk.Zero(head.account.reserved.Load())
	chk.Equal(uint64(1), ben.account.reserved.Load(), "a held cover stays")

	// The junior claims, runs, and releases: the head is covered.
	chk.Nil(tp.ClaimRegistered(ben))
	tp.Release(1)
	chk.True(head.Claimable())
	chk.Nil(tp.ClaimRegistered(head))
	tp.Release(1)
	head.Free()
	ben.Free()
}

// TestOrder_OwnerPlacedPastUncoverableHead pins rule 1's exception
// (docs/plan/order-entitlement.md): with nothing in use, the evaluating
// owner's arm places its cover past a present head that borrowable cannot
// cover, without firing anything (its re-check follows).
func TestOrder_OwnerPlacedPastUncoverableHead(t *testing.T) {
	chk := require.New(t)
	tp := newTestPool(3)

	chk.Equal(3, tp.TryReserve(3))
	head := NewDemand()
	headAtt := &countingAttendant{}
	head.attendant = headAtt
	tp.Register(head, accountPool.Get(), 3, 0, 0)
	owner := NewDemand()
	tp.Register(owner, accountPool.Get(), 1, 0, 0)
	tp.ReleaseReserved(1)
	chk.Zero(owner.account.reserved.Load(), "behind an uncovered head")

	relay := &countingAttendant{deaf: true}
	owner.SetAttendant(relay)
	chk.Equal(uint64(1), owner.account.reserved.Load(), "the arm's evaluation places the owner")
	chk.Zero(relay.fired.Load(), "the arming owner is its own attendance: nothing fires")
	chk.False(owner.wakeOutstanding, "and nothing is recorded: the owner's re-check is the taker")
	chk.Nil(tp.ClaimRegistered(owner))
	tp.Release(1)
	tp.ReleaseReserved(2)
	chk.Equal(uint64(3), head.account.reserved.Load())
	chk.Nil(tp.ClaimRegistered(head))
	tp.Release(3)
	head.Free()
	owner.Free()
}

// TestOutstandingWake_DeliveryAndCarriedDraw pins the other two landing
// sites: a delivery fill that completes a reservation and lands its wake
// leaves an outstanding obligation, a deaf one leaves none, and a
// registering party's carried draw covers by order like any other capital.
func TestOutstandingWake_DeliveryAndCarriedDraw(t *testing.T) {
	chk := require.New(t)

	l, _ := newLedger(1)
	chk.Equal(uint64(1), l.tryReserve(1))
	l.inUse.Add(1)
	d, att := registerDemand(l, 1)
	l.release(1)
	chk.Equal(int64(1), att.fired.Load())
	chk.True(d.wakeOutstanding, "a landed completing delivery is an outstanding obligation")

	l2, _ := newLedger(1)
	chk.Equal(uint64(1), l2.tryReserve(1))
	l2.inUse.Add(1)
	d2, att2 := registerDemand(l2, 1)
	att2.deaf = true
	l2.release(1)
	chk.Equal(int64(1), att2.fired.Load())
	chk.False(d2.wakeOutstanding, "a deaf delivery rolls as ratified — no obligation")

	l3, _ := newLedger(1)
	chk.Equal(uint64(1), l3.tryReserve(1))
	senior, seniorAtt := registerDemand(l3, 1)
	carrier := NewDemand()
	l3.register(carrier, accountPool.Get(), 1, 1, 0)
	chk.Equal(int64(1), seniorAtt.fired.Load(), "the carried draw covers the standing party by order")
	chk.True(senior.wakeOutstanding, "a landed placement is an outstanding obligation")
}

// TestOutstandingWake_RegisterAndResetClear pins the identity hygiene: an
// obligation is settled by its owner within one admission — a fresh
// registration and a recycle both start with no wake owed.
func TestOutstandingWake_RegisterAndResetClear(t *testing.T) {
	chk := require.New(t)
	l, _ := newLedger(1)

	d, _ := registerDemand(l, 1)
	d.wakeOutstanding = true
	chk.Nil(l.claimRegistered(d), "the claim consumes the wake by retiring the demand")

	l.release(1)
	l.register(d, accountPool.Get(), 1, l.tryReserve(1), 0)
	chk.False(d.wakeOutstanding, "a fresh registration is born with no wake owed")

	d.wakeOutstanding = true
	chk.Nil(l.claimRegistered(d))
	l.release(1)
	d.Reset()
	chk.False(d.wakeOutstanding)
}

// TestOrder_PresentPeersDoNotPingPong pins the rest two present peers
// reach at one pool when both are blocked elsewhere: a landing makes one
// whole; its attempt fails at the other pool; it forwards the wake — and the
// unit stays with it, because a present owner's capital never moves backward
// to a junior. The pool is at rest; nothing lands again until something new
// happens. Before rule 2 the forward lent the unit to the other peer, whose
// forward lent it back: a busy wait for as long as the other pool was held.
func TestOrder_PresentPeersDoNotPingPong(t *testing.T) {
	chk := require.New(t)
	tp := newTestPool(1)
	l := &tp.ledger

	chk.Equal(1, tp.TryReserve(1))
	x := NewDemand()
	xAtt := &countingAttendant{}
	x.attendant = xAtt
	tp.Register(x, accountPool.Get(), 1, 0, 0)
	y := NewDemand()
	yAtt := &countingAttendant{}
	y.attendant = yAtt
	tp.Register(y, accountPool.Get(), 1, 0, 0)

	// The release delivers to the front-most shortfall: x lands.
	tp.Release(1)
	chk.True(x.Satisfied())
	chk.Equal(int64(1), xAtt.fired.Load())
	chk.True(x.wakeOutstanding, "landed: pending motion")

	// x's attempt fails at its other pool; x forwards the wake it holds.
	xAtt.last.Forward()
	chk.False(x.wakeOutstanding)
	chk.True(x.Satisfied(), "the unit stays with the present senior")
	chk.False(y.Satisfied())
	chk.Zero(yAtt.fired.Load(), "nothing is lent to the junior")

	// Further evaluations of the unchanged pool move nothing.
	l.ForwardWake()
	chk.True(x.Satisfied())
	chk.Equal(int64(1), xAtt.fired.Load())
	chk.Zero(yAtt.fired.Load())
}

// TestNotify_DeafOfferChangesNothing pins rule 4 at the fill: a completing
// fill whose offer finds the attendant deaf leaves the demand as it is — no
// wake outstanding and no decline — and later evaluations neither re-offer
// it nor lend its balance while its owner is present. Once its owner is
// known absent, the balance is patient capital a junior may borrow.
func TestNotify_DeafOfferChangesNothing(t *testing.T) {
	chk := require.New(t)
	tp := newTestPool(3)
	l := &tp.ledger

	chk.Equal(3, tp.TryReserve(3))
	x := NewDemand()
	xAtt := &countingAttendant{deaf: true}
	x.attendant = xAtt
	tp.Register(x, accountPool.Get(), 2, 0, 0)
	tp.ReleaseReserved(2)
	chk.True(x.Satisfied(), "placed at rest")
	chk.Equal(int64(1), xAtt.fired.Load(), "the completion of the placement")
	chk.Equal(int64(0), xAtt.landed.Load())
	chk.False(x.wakeOutstanding)

	l.ForwardWake()
	chk.Equal(int64(1), xAtt.fired.Load(), "no re-offer")

	// A junior cannot borrow from the present senior.
	z := NewDemand()
	zAtt := &countingAttendant{}
	z.attendant = zAtt
	tp.Register(z, accountPool.Get(), 2, 0, 0)
	l.ForwardWake()
	chk.False(z.Satisfied(), "a present owner's balance does not move backward")
	chk.Equal(uint64(2), x.account.reserved.Load())

	// x's owner goes away: it stands behind the present junior, whose
	// cover it was holding.
	xAtt.absent = true
	l.ForwardWake()
	chk.True(z.Claimable(), "an absent owner's cover goes to the present party by order")
	chk.Equal(uint64(0), x.account.reserved.Load())
	chk.Nil(tp.ClaimRegistered(z))
	z.Free()
	tp.Release(2)
	tp.check(t, 1)
}

// TestDeliver_FillsAbsentLast pins the delivery tiers: a release serves
// present shortfalls in seat order before any absent one, however senior;
// absent parties are refilled only when no present party is short.
func TestDeliver_FillsAbsentLast(t *testing.T) {
	chk := require.New(t)
	tp := newTestPool(2)

	chk.Equal(2, tp.TryReserve(2))
	x := NewDemand()
	xAtt := &countingAttendant{absent: true}
	x.attendant = xAtt
	tp.Register(x, accountPool.Get(), 1, 0, 0)
	y := NewDemand()
	yAtt := &countingAttendant{}
	y.attendant = yAtt
	tp.Register(y, accountPool.Get(), 1, 0, 0)

	tp.ReleaseReserved(1)
	chk.True(y.Claimable(), "the present junior is served first")
	chk.Equal(uint64(0), x.account.reserved.Load(), "the absent senior waits")
	chk.Zero(xAtt.fired.Load(), "no offer to the absent senior: delivery never filled it")

	// With no present party short, the next release fills the absent one.
	chk.Nil(tp.ClaimRegistered(y))
	y.Free()
	tp.ReleaseReserved(1)
	chk.True(x.Satisfied(), "absent is filled last, not never")
	tp.Release(1)
}

// TestForward_ShortDemandStaysPresented pins the forward's decline as the
// GRANT's, not the demand's. x is funded whole and its wake lands; before its
// owner's attempt can claim, a returning parked party recalls the unit, so x
// is short again. The owner's attempt then misses, re-presents, and forwards
// the wake it held: x must not come out declined — its owner is attentive and
// there is no standing grant to lend — else the walk skips it and delivery
// serves it last for as long as anyone ahead absorbs refills (the daneel
// still of 2026-09-12, seed 6923660203858).
func TestForward_ShortDemandStaysPresented(t *testing.T) {
	chk := require.New(t)
	tp := newTestPool(1)
	l := &tp.ledger

	// The unit is out privately; x registers short and the unit returns: x
	// is funded whole and its wake lands.
	chk.Equal(1, tp.TryReserve(1))
	x := NewDemand()
	xAtt := &countingAttendant{}
	x.attendant = xAtt
	tp.Register(x, accountPool.Get(), 1, 0, 0)
	tp.ReleaseReserved(1)
	chk.True(x.Satisfied())
	chk.Equal(int64(1), xAtt.fired.Load())
	chk.True(x.wakeOutstanding)

	// A returning parked party claims at the front and recalls x's unit
	// before x's owner attempts: x is short again.
	returner := accountPool.Get()
	cl := tp.ClaimParked(returner, 1, 0)
	chk.NotNil(cl)
	claimed, err := tp.AwaitClaim(cl, nil)
	chk.NoError(err)
	chk.True(claimed, "the recall repays the returner from x's grant")
	chk.False(x.Satisfied())

	// x's owner attempts, misses, re-presents, and forwards the held wake.
	x.SetAttendant(xAtt)
	xAtt.last.Forward()
	chk.False(x.wakeOutstanding, "the forward settles the wake")
	chk.False(x.declined(l), "a short demand whose owner just re-presented is not declined by the forward")

	// The returner finishes: delivery serves the presented x first.
	tp.Release(1)
	chk.True(x.Satisfied())
	chk.Equal(int64(2), xAtt.fired.Load())
	l.mu.Lock()
	chk.True(x.wakeOutstanding)
	l.mu.Unlock()
	chk.Nil(tp.ClaimRegistered(x), "whole: the claim converts at once")
	tp.Release(1)
	x.Free()
}
