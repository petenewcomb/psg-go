// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package permits

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestFundWalk_FrontMostFirst pins the walk's beneficiary: the front-most
// unsatisfied demand is served first, its sources reach a senior ahead only
// when that senior's owner is known absent, and a landed wake commits the
// capital there and stops the walk (docs/plan/capital-movement.md, rules 1-2).
func TestFundWalk_FrontMostFirst(t *testing.T) {
	chk := require.New(t)
	l, _ := newLedger(2)

	// One unit runs in-use; the other rests in an absent senior's completed
	// reservation.
	chk.Equal(uint64(2), l.tryReserve(2))
	l.inUse.Add(1)

	head, headAtt := registerDemand(l, 1)
	head.account.reserved.Add(1)
	headAtt.absent = true
	junior, juniorAtt := registerDemand(l, 1)

	l.mu.Lock()
	landed, granted := l.fundWalk(nil)
	l.mu.Unlock()

	chk.True(landed)
	chk.True(granted)
	chk.Equal(uint64(1), junior.account.reserved.Load())
	chk.Equal(int64(1), juniorAtt.fired.Load(), "completion fires the beneficiary's attendant")
	chk.Equal(uint64(0), head.account.reserved.Load(), "an absent senior lends at rest")
	chk.Zero(headAtt.fired.Load())
	chk.Same(head, l.anchor.Load(), "the drained holder keeps its seat and anchors, owed by delivery order")
}

// TestFundWalk_PresentSeniorDoesNotLend pins rule 2's other half: a present
// senior's completed reservation is never drained backward, so a junior the
// walk cannot cover from juniors or absent seniors is left as it is.
func TestFundWalk_PresentSeniorDoesNotLend(t *testing.T) {
	chk := require.New(t)
	l, _ := newLedger(2)

	chk.Equal(uint64(2), l.tryReserve(2))
	l.inUse.Add(1)

	head, headAtt := registerDemand(l, 1)
	head.account.reserved.Add(1)
	junior, juniorAtt := registerDemand(l, 1)

	l.mu.Lock()
	landed, granted := l.fundWalk(nil)
	l.mu.Unlock()

	chk.False(landed)
	chk.False(granted, "nothing may cover the junior")
	chk.Equal(uint64(1), head.account.reserved.Load(), "the present senior keeps its reservation")
	chk.Equal(uint64(0), junior.account.reserved.Load())
	chk.Zero(headAtt.fired.Load())
	chk.Zero(juniorAtt.fired.Load())
}

// TestFundWalk_RollsPastAbsentHeads pins rule 1's exception: the walk passes
// a head whose owner is known absent and serves the next present demand in
// the same evaluation; the absent head is offered nothing.
func TestFundWalk_RollsPastAbsentHeads(t *testing.T) {
	chk := require.New(t)
	l, _ := newLedger(2)

	chk.Equal(uint64(2), l.tryReserve(2))
	l.inUse.Add(1)

	source, sourceAtt := registerDemand(l, 1)
	source.account.reserved.Add(1)
	sourceAtt.absent = true
	away, awayAtt := registerDemand(l, 1)
	awayAtt.absent = true
	parked, parkedAtt := registerDemand(l, 1)

	l.mu.Lock()
	landed, granted := l.fundWalk(nil)
	l.mu.Unlock()

	chk.True(landed)
	chk.True(granted)
	chk.Equal(uint64(1), parked.account.reserved.Load(), "the capital lands on the present owner")
	chk.Equal(int64(1), parkedAtt.fired.Load())
	chk.True(parked.wakeOutstanding, "the landed wake stands outstanding until its owner settles it")
	chk.Equal(uint64(0), away.account.reserved.Load(), "the absent head is passed over")
	chk.Zero(awayAtt.fired.Load(), "and offered nothing")
	chk.Equal(uint64(0), source.account.reserved.Load())
	chk.Zero(sourceAtt.fired.Load())
}

// TestFundWalk_DeafPresentHeadKeepsCapital pins rule 4: a deaf offer to a
// present owner changes nothing — the capital stays with it, the walk stops
// there, and later evaluations neither re-offer it nor move it on, because
// the owner's own re-check is coming.
func TestFundWalk_DeafPresentHeadKeepsCapital(t *testing.T) {
	chk := require.New(t)
	l, _ := newLedger(2)

	chk.Equal(uint64(2), l.tryReserve(2))
	l.inUse.Add(1)

	source, sourceAtt := registerDemand(l, 1)
	source.account.reserved.Add(1)
	sourceAtt.absent = true
	head, headAtt := registerDemand(l, 1)
	headAtt.deaf = true
	junior, juniorAtt := registerDemand(l, 1)

	l.mu.Lock()
	landed, granted := l.fundWalk(nil)
	l.mu.Unlock()
	chk.True(granted)
	chk.True(landed, "a present head ends the walk whether or not its offer landed")
	chk.Equal(uint64(1), head.account.reserved.Load(), "the deaf present head keeps the grant")
	chk.Equal(uint64(0), junior.account.reserved.Load(), "nothing rolls on to the next door")
	chk.Equal(int64(1), headAtt.fired.Load())
	chk.False(head.wakeOutstanding, "a deaf offer records nothing")

	// A second evaluation of the unchanged queue moves nothing and offers
	// nothing: the head is satisfied and present, so not a source.
	l.mu.Lock()
	landed, granted = l.fundWalk(nil)
	l.mu.Unlock()
	chk.False(landed)
	chk.False(granted)
	chk.Equal(uint64(1), head.account.reserved.Load())
	chk.Equal(int64(1), headAtt.fired.Load(), "no re-offer")
	chk.Zero(juniorAtt.fired.Load())
}

// TestFundOne_PrefixNearestFirstHeadLast pins the source order among absent
// seniors: they drain nearest the beneficiary first, so the most senior
// holder is disturbed last and keeps its balance when the shortfall is
// covered earlier.
func TestFundOne_PrefixNearestFirstHeadLast(t *testing.T) {
	chk := require.New(t)
	l, _ := newLedger(3)

	chk.Equal(uint64(3), l.tryReserve(3))
	l.inUse.Add(1)

	head, headAtt := registerDemand(l, 1)
	head.account.reserved.Add(1)
	headAtt.absent = true
	near, nearAtt := registerDemand(l, 1)
	near.account.reserved.Add(1)
	nearAtt.absent = true
	ben, _ := registerDemand(l, 1)

	l.mu.Lock()
	completed := l.fundOne(ben, false)
	l.mu.Unlock()

	chk.True(completed)
	chk.Equal(uint64(1), ben.account.reserved.Load())
	chk.Equal(uint64(0), near.account.reserved.Load(), "absent seniors drain nearest the beneficiary first")
	chk.Equal(uint64(1), head.account.reserved.Load(), "the most senior holder is disturbed last")
}

// TestFundOne_JuniorsBeforePrefix pins the source priority between the two
// passes: juniors behind the beneficiary drain first — they cannot advance
// before it, so that drain costs nothing in service order — and the
// satisfied prefix ahead is touched only as the last resort.
func TestFundOne_JuniorsBeforePrefix(t *testing.T) {
	chk := require.New(t)
	l, _ := newLedger(3)

	chk.Equal(uint64(3), l.tryReserve(3))
	l.inUse.Add(1)

	head, _ := registerDemand(l, 1)
	head.account.reserved.Add(1)
	ben, _ := registerDemand(l, 1)
	junior, _ := registerDemand(l, 1)
	junior.account.reserved.Add(1)

	l.mu.Lock()
	completed := l.fundOne(ben, false)
	l.mu.Unlock()

	chk.True(completed)
	chk.Equal(uint64(1), ben.account.reserved.Load())
	chk.Equal(uint64(0), junior.account.reserved.Load(), "juniors behind drain first")
	chk.Equal(uint64(1), head.account.reserved.Load(), "the prefix is the last resort")
}

// TestFundOne_CompleteOnlyUnlessPartial pins the walk's skip rule: with
// sources short of the shortfall, nothing moves at all — a candidate the
// walk cannot complete is skipped without perturbing the queue — while the
// partial mode (the consult's gather-to-front) moves what there is and
// reports incomplete.
func TestFundOne_CompleteOnlyUnlessPartial(t *testing.T) {
	chk := require.New(t)
	l, _ := newLedger(3)

	chk.Equal(uint64(3), l.tryReserve(3))
	l.inUse.Add(1)

	source, sourceAtt := registerDemand(l, 1)
	source.account.reserved.Add(1)
	sourceAtt.absent = true
	ben, benAtt := registerDemand(l, 2)

	l.mu.Lock()
	completed := l.fundOne(ben, false)
	l.mu.Unlock()
	chk.False(completed)
	chk.Equal(uint64(1), source.account.reserved.Load(), "an uncoverable candidate moves nothing")
	chk.Equal(uint64(0), ben.account.reserved.Load())

	l.mu.Lock()
	completed = l.fundOne(ben, true)
	l.mu.Unlock()
	chk.False(completed)
	chk.Equal(uint64(0), source.account.reserved.Load(), "the partial gather assembles what there is")
	chk.Equal(uint64(1), ben.account.reserved.Load())
	chk.Zero(benAtt.fired.Load(), "no completion, no wake")
}

// TestOutstandingWake_BystanderDefersUntilForward pins the conserved-wake
// settle contract across its full cycle. A landed grant leaves an
// outstanding wake on the recipient, and while it stands the entry reads as
// pending motion: a bystander evaluation defers whole — it cannot drain the
// granted-and-awaited reservation. The owner's own Forward clears the
// obligation; its present owner keeps the grant, which moves again only
// toward the front: when the absent senior it came from returns and
// re-presents, it takes it back from its junior.
func TestOutstandingWake_BystanderDefersUntilForward(t *testing.T) {
	chk := require.New(t)
	tp := newTestPool(2)
	l := &tp.ledger

	// One unit is parked as in-use to hold every evaluation off during
	// setup; the other rests in the absent head's completed reservation.
	chk.Equal(2, tp.TryReserve(2))
	l.inUse.Add(1)
	head := NewDemand()
	headAtt := &countingAttendant{absent: true}
	head.attendant = headAtt
	tp.Register(head, accountPool.Get(), 1, 0, 0)
	head.account.reserved.Add(1)
	ben := NewDemand()
	benAtt := &countingAttendant{}
	ben.attendant = benAtt
	tp.Register(ben, accountPool.Get(), 1, 0, 0)

	l.mu.Lock()
	landed, _ := l.fundWalk(nil)
	l.mu.Unlock()
	chk.True(landed)
	chk.Equal(int64(1), benAtt.fired.Load())
	chk.True(ben.wakeOutstanding, "the landed grant is an outstanding obligation")

	// The parked unit returns: the outstanding wake reads as pending motion
	// and defers the bystander evaluation whole.
	l.inUse.Add(-1)
	l.mu.Lock()
	_, ok := l.stillness(nil)
	l.mu.Unlock()
	chk.False(ok)
	chk.Equal(uint64(1), ben.account.reserved.Load(), "no bystander moves a granted-and-awaited reservation")
	chk.Equal(int64(1), benAtt.fired.Load(), "and no wake re-fires")

	// The owner forwards the wake it holds: the attempt ran and could not
	// convert. Its owner is present, so the grant stays.
	benAtt.last.Forward()
	chk.False(ben.wakeOutstanding, "the forward settles the obligation")
	chk.Equal(uint64(1), ben.account.reserved.Load(), "a present owner's grant does not move backward")
	chk.Equal(uint64(0), head.account.reserved.Load())

	// The head's owner returns and re-presents: as its own attendance it
	// takes the unit back from its junior, toward the front.
	headAtt.absent = false
	head.SetAttendant(headAtt)
	chk.Equal(uint64(1), head.account.reserved.Load(), "the returning senior is funded from its junior")
	chk.Equal(uint64(0), ben.account.reserved.Load())
	chk.Zero(headAtt.fired.Load(), "own attendance: nothing fires")
}

// TestFundWalk_ArmingFundsOwnerFromJuniors pins the arm as the owner's own
// attendance: a registered owner's arm re-evaluates with the owner as self —
// the walk serves it from its juniors, counts the completion landed without
// firing anything (the owner's re-check follows), and stops — so even a deaf
// incoming attendant cannot lose the grant.
func TestFundWalk_ArmingFundsOwnerFromJuniors(t *testing.T) {
	chk := require.New(t)
	tp := newTestPool(2)
	l := &tp.ledger

	chk.Equal(2, tp.TryReserve(2))
	l.inUse.Add(1)
	owner := NewDemand() // registered through the Pool: the arm below must find it
	owner.attendant = &countingAttendant{deaf: true}
	tp.Register(owner, accountPool.Get(), 1, 0, 0)
	junior, juniorAtt := registerDemand(l, 1)
	junior.account.reserved.Add(1)
	l.inUse.Add(-1)

	relay := &countingAttendant{deaf: true}
	owner.SetAttendant(relay)
	chk.Equal(uint64(1), owner.account.reserved.Load(), "the arm's evaluation funds the owner from its junior")
	chk.Equal(uint64(0), junior.account.reserved.Load())
	chk.Zero(relay.fired.Load(), "the arming owner is its own attendance: nothing fires")
	chk.False(owner.wakeOutstanding, "and nothing is recorded: the owner's re-check is the taker")
	chk.Zero(juniorAtt.fired.Load())
	chk.Same(relay, owner.attendant, "the attendant stands armed for what lands later")
}

// TestOutstandingWake_DeliveryAndDistributeFills pins the other two landing
// sites: a delivery fill that completes a reservation and lands its wake
// leaves the same outstanding obligation the fund walk's grant does, a deaf
// one leaves none, and a registering party's distribute behaves as delivery.
func TestOutstandingWake_DeliveryAndDistributeFills(t *testing.T) {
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
	chk.Equal(int64(1), seniorAtt.fired.Load(), "the carried balance distributes to the standing shortfall")
	chk.True(senior.wakeOutstanding, "a landed distribute fill is an outstanding obligation")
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

// TestFundWalk_RequiresEmptyClaimantQueue pins the walk's entry contract: it
// runs only while the claimant queue is empty (its sole caller is the
// stillness evaluation's demand branch, which a standing front claimant
// preempts), and it asserts as much on entry.
func TestFundWalk_RequiresEmptyClaimantQueue(t *testing.T) {
	chk := require.New(t)
	l, _ := newLedger(2)

	// A registered arrival with a partial draw misses its claim and parks
	// as a claimant carrying its residue.
	chk.Equal(uint64(2), l.tryReserve(2))
	l.inUse.Add(1)
	hc := accountPool.Get()
	dc := NewDemand()
	l.register(dc, hc, 2, 1, 0)
	c := l.claimRegistered(dc)
	chk.NotNil(c)

	registerDemand(l, 1)
	l.mu.Lock()
	chk.Panics(func() { l.fundWalk(nil) }, "the walk must refuse to run past a standing claimant")
	l.mu.Unlock()
}

// TestFundWalk_PresentPeersDoNotPingPong pins the rest two present peers
// reach at one pool when both are blocked elsewhere: a landing makes one
// whole; its attempt fails at the other pool; it forwards the wake — and the
// unit stays with it, because a present owner's capital never moves backward
// to a junior. The pool is at rest; nothing lands again until something new
// happens. Before rule 2 the forward lent the unit to the other peer, whose
// forward lent it back: a busy wait for as long as the other pool was held.
func TestFundWalk_PresentPeersDoNotPingPong(t *testing.T) {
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

// TestFundOne_DrainsAbsentPartialAhead pins the case the 08-30 ruling
// (fb36042) opened declined lending for: a short senior's partial balance
// standing ahead of a front one unit short. When the senior's owner is known
// absent its partial is patient capital, and the walk lends it to the
// present demand behind; without that both would stand short forever with a
// free unit between them.
func TestFundOne_DrainsAbsentPartialAhead(t *testing.T) {
	chk := require.New(t)
	l, _ := newLedger(3)

	chk.Equal(uint64(3), l.tryReserve(3))
	l.inUse.Add(1)
	x, xAtt := registerDemand(l, 2)
	x.account.reserved.Add(1)
	xAtt.absent = true
	y, yAtt := registerDemand(l, 2)
	y.account.reserved.Add(1)
	l.inUse.Add(-1)

	l.mu.Lock()
	landed, granted := l.fundWalk(nil)
	l.mu.Unlock()
	chk.True(granted)
	chk.True(landed)
	chk.True(y.Satisfied(), "the absent senior's partial completes the present junior")
	chk.Equal(uint64(0), x.account.reserved.Load())
	chk.Equal(int64(1), yAtt.fired.Load())
	chk.Zero(xAtt.fired.Load())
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
	chk.True(x.Satisfied())
	chk.Equal(int64(1), xAtt.fired.Load(), "the completing fill makes the offer")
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

	// x's owner goes away: its balance is lent to the junior.
	xAtt.absent = true
	l.ForwardWake()
	chk.True(z.Satisfied(), "an absent owner's balance is patient capital")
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
	chk.True(y.Satisfied(), "the present junior is served first")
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
	chk.False(x.isDeclined(), "a short demand whose owner just re-presented is not declined by the forward")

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
