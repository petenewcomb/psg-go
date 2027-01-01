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

// countingAttendant records completion wakes for a registered demand. It
// reports the wake landed unless deaf is set — a deaf attendant models the
// relay of a queue whose only driver is captured elsewhere, where the wake
// persists as a credit nobody will see.
type countingAttendant struct {
	fired     atomic.Int64 // offers made (landed or refused)
	landed    atomic.Int64 // offers that landed
	completed atomic.Int64 // landed completion wakes (naming the demand; a barged head's wake names the ledger)
	deaf      bool
	absent    bool // the owner is known absent (docs/plan/capital-movement.md, rule 3)
	last      Wake // the wake most recently landed here, the owner's to settle
}

// Absent implements the attendant's presence report.
func (a *countingAttendant) Absent() bool { return a.absent }

func (a *countingAttendant) Notify(n Wake) bool {
	a.fired.Add(1)
	if a.deaf {
		return false
	}
	a.landed.Add(1)
	if n.d != nil && !n.offer {
		a.completed.Add(1)
	}
	a.last = n
	return true
}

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

// registerDemandAt is registerDemand through the pool, so the demand knows
// its pool and a wake it holds can be forwarded.
func registerDemandAt(tp *testPool, w int) (*Demand, *countingAttendant) {
	d := NewDemand()
	att := &countingAttendant{}
	d.attendant = att
	drawn := tp.TryReserve(w)
	tp.Register(d, accountPool.Get(), w, drawn, 0)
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

// TestLedger_ReleaseCoversAWaitingHead: a release covers a registered
// demand that stands short. Nothing else is in use, so no release would
// come to offer again: the cover is placed, and only the residue reaches
// the pot. The claim converts it.
func TestLedger_ReleaseCoversAWaitingHead(t *testing.T) {
	l, sem := newLedger(5)

	// A consumes the pot.
	require.Equal(t, uint64(5), l.tryReserve(5))
	l.claimPrivate(5)

	// B arrives heavier than anything free: draws nothing, registers, and
	// becomes the anchor.
	d, att := registerDemand(l, 3)
	assert.Same(t, d, l.anchor.Load())

	l.release(5)
	assert.Equal(t, uint64(3), d.account.reserved.Load(), "placed at rest")
	assert.Equal(t, int64(1), att.fired.Load())
	assert.False(t, att.last.offer)
	assert.Nil(t, l.anchor.Load(), "a satisfied demand no longer anchors")
	assert.Equal(t, uint64(3), checkedOut(sem), "the pot got the residue")

	// Claim-only retirement: the satisfied entry leaves at its claim.
	require.Nil(t, l.claimRegistered(d))
	assert.Equal(t, int64(3), l.inUse.Load())
	assert.Zero(t, d.account.reserved.Load())
}

// TestLedger_ReleaseCompletesTheHeadOnly pins the release under borrowable
// capital (docs/plan/borrowable-capital.md): a release completes the head
// whole or joins borrowable; nothing assembles in a reservation, and a
// satisfied senior's whole reservation is its own until its claim. The
// heads here are overtaken (each one's allowance set to zero), so every
// release that covers the head delivers.
func TestLedger_ReleaseCompletesTheHeadOnly(t *testing.T) {
	l, _ := newLedger(4)

	require.Equal(t, uint64(4), l.tryReserve(4))
	l.claimPrivate(4)

	b, attB := registerDemand(l, 2)
	c, attC := registerDemand(l, 3)
	l.overtake.Store(0)

	// Two units complete B whole; the anchor advances to C, still empty.
	l.release(2)
	assert.Equal(t, int64(1), attB.fired.Load())
	assert.Equal(t, uint64(2), b.account.reserved.Load(), "the head is completed whole")
	assert.Equal(t, uint64(0), c.account.reserved.Load())
	assert.Same(t, c, l.anchor.Load(), "anchor advances past the satisfied front")
	assert.Equal(t, int64(3), l.sentinel.Load(), "the sentinel is the new head's need")

	// Two more cannot complete C: they join borrowable, lock-free, and C's
	// reservation stays empty. B's whole reservation is untouched — it is
	// in motion, its claim imminent.
	l.release(2)
	assert.Equal(t, uint64(0), c.account.reserved.Load(), "nothing assembles in the head's reservation")
	assert.Equal(t, int64(2), l.borrowable.Load(), "the units are borrowable")
	assert.Zero(t, attC.fired.Load(), "the head stays short — no wake")
	assert.Equal(t, uint64(2), b.account.reserved.Load(), "the satisfied senior keeps its balance")
	assert.Same(t, c, l.anchor.Load())

	// The senior's claim converts whole, and its release with borrowable
	// covers C: C is completed under the lock, the residue flushes to the
	// pot, and nothing rests borrowable with no head.
	require.Nil(t, l.claimRegistered(b))
	l.overtake.Store(0)
	l.release(2)
	assert.Equal(t, uint64(3), c.account.reserved.Load())
	assert.Equal(t, int64(1), attC.fired.Load(), "the completing delivery fires the one wake")
	assert.Equal(t, int64(0), l.borrowable.Load(), "no head: borrowable flushed")
	assert.Equal(t, int64(0), l.sentinel.Load())
	assert.Nil(t, l.anchor.Load())
}

// TestLedger_BargedHeadIsWokenToDrawForItself pins the bound
// (docs/plan/borrowable-capital.md): a party that becomes head may be
// barged by up to one turnover of the resource's other units. While that
// allowance lasts a release deposits; a deposit that covers the head wakes
// it rather than delivering and spends nothing, a returning claimant that
// takes the capital ahead of it spends the allowance, and the head takes
// the capital in its own claim when it is still there.
func TestLedger_BargedHeadIsWokenToDrawForItself(t *testing.T) {
	l, sem := newLedger(4)

	require.Equal(t, uint64(4), l.tryReserve(4))
	l.claimPrivate(4)
	d, att := registerDemand(l, 1)
	assert.Equal(t, int64(3), l.overtake.Load(), "checked out less the head's weight")

	// A release deposits and wakes the head; nothing is delivered.
	l.release(1)
	assert.Equal(t, int64(1), att.fired.Load(), "the covering deposit wakes the barged head")
	assert.Equal(t, uint64(0), d.account.reserved.Load(), "nothing is delivered to a barged head")
	assert.Equal(t, int64(1), l.borrowable.Load())
	assert.Equal(t, int64(3), l.overtake.Load(), "a deposit barges nobody")

	// A returning claimant takes the capital lock-free, ahead of the head.
	a := accountPool.Get()
	assert.Nil(t, l.claimParked(a, 1), "the claimant barges")
	assert.Equal(t, int64(0), l.borrowable.Load())
	assert.Equal(t, int64(2), l.overtake.Load(), "the barging spent the head's allowance")

	// The head's claim finds nothing and waits as a claimant, still head
	// with its allowance; its release deposits again and wakes it, and the
	// claim now draws the capital.
	cl := l.claimRegistered(d)
	require.NotNil(t, cl, "the woken head's claim missed: a claimant drew first")
	assert.Equal(t, int64(2), l.overtake.Load(), "the same party stays head with its allowance")
	claimDone := make(chan bool, 1)
	go func() {
		claimed, _ := l.awaitClaim(cl, nil)
		claimDone <- claimed
	}()
	l.release(1)
	assert.True(t, <-claimDone, "the woken claimant draws borrowable in its finish")
	assert.Equal(t, int64(0), l.borrowable.Load(), "no head: borrowable flushed")
	assert.Equal(t, int64(0), l.sentinel.Load())
	assert.Equal(t, 4, sem.CheckedOut(), "the barging claimant, the head, and two private holders")
	assert.Nil(t, l.head)
}

// TestLedger_ClaimantBehindTheFrontBarges: a claimant that is neither the
// front party nor offered, drawing borrowable at its finish, takes capital
// ahead of the front, and spends the front's allowance.
func TestLedger_ClaimantBehindTheFrontBarges(t *testing.T) {
	l, _ := newLedger(4)

	require.Equal(t, uint64(4), l.tryReserve(4))
	l.claimPrivate(4)
	front := l.claimParked(accountPool.Get(), 2)
	require.NotNil(t, front)
	assert.Equal(t, int64(2), l.overtake.Load(), "checked out less the front's weight")
	behind := l.claimParked(accountPool.Get(), 1)
	require.NotNil(t, behind)

	// One unit cannot cover the front; the claimant behind it takes it.
	l.release(1)
	assert.Zero(t, front.account.reserved.Load())
	require.True(t, l.finishClaim(behind))
	assert.Equal(t, int64(1), l.overtake.Load(), "the draw passed the front")

	// A release passes nobody, and the front takes its cover.
	l.release(2)
	assert.Equal(t, int64(1), l.overtake.Load())
	require.True(t, l.finishClaim(front))
}

// TestLedger_HeadServedByHandoffOnceOvertaken pins the other side of the
// bound: once the head has been barged by its allowance, a release that can
// complete it does, under the mutex; until then a release only offers.
func TestLedger_HeadServedByHandoffOnceOvertaken(t *testing.T) {
	l, _ := newLedger(3)

	require.Equal(t, uint64(3), l.tryReserve(3))
	l.claimPrivate(3)
	d, att := registerDemand(l, 1)
	assert.Equal(t, int64(2), l.overtake.Load())

	// Releases only offer while nobody barges, however many pass.
	l.release(1)
	assert.Equal(t, int64(1), att.fired.Load())
	assert.Zero(t, d.account.reserved.Load(), "offered, not delivered")
	assert.Equal(t, int64(2), l.overtake.Load())

	// Two returning claimants barge past the head and spend its allowance.
	assert.Nil(t, l.claimParked(accountPool.Get(), 1))
	l.release(1)
	assert.Nil(t, l.claimParked(accountPool.Get(), 1))
	assert.Equal(t, int64(0), l.overtake.Load(), "barged by the whole allowance")

	// Now a release that covers the head completes it.
	l.release(1)
	assert.Equal(t, uint64(1), d.account.reserved.Load(), "delivered, not merely offered")
	assert.Equal(t, int64(0), l.borrowable.Load())
	require.Nil(t, l.claimRegistered(d))

	// A head needing everything is in handoff from the start.
	f, attF := registerDemand(l, 3)
	assert.Equal(t, int64(0), l.overtake.Load())
	l.release(1)
	l.release(1)
	assert.Zero(t, attF.fired.Load())
	l.release(1)
	assert.Equal(t, int64(1), attF.fired.Load(), "handoff: the release completes the head under the mutex")
	assert.Equal(t, uint64(3), f.account.reserved.Load())
}

// TestLedger_OneSectionOffersTheCoveredPrefix pins prefix offers
// (docs/plan/borrowable-capital.md): the order defines the entitlement, so
// borrowable covers the parties in service order, and the section a
// crossing runs offers every party it covers and publishes the first
// uncovered party's threshold. Nothing is held back from a party behind
// the front (PN 2026-12-09).
func TestLedger_OneSectionOffersTheCoveredPrefix(t *testing.T) {
	tp := newTestPool(8)
	l := &tp.ledger

	require.Equal(t, uint64(8), l.tryReserve(8))
	l.claimPrivate(8)
	d1, att1 := registerDemandAt(tp, 2)
	d2, att2 := registerDemandAt(tp, 1)
	d3, att3 := registerDemandAt(tp, 3)
	assert.Equal(t, int64(2), l.sentinel.Load(), "nothing at hand: the threshold is the front party's need")

	// One unit cannot cover the front party: it rests, and no section runs.
	l.release(1)
	assert.Equal(t, int64(1), l.borrowable.Load())
	assert.Zero(t, att1.fired.Load())

	// Three more: four at hand cover the front and the party behind it, and
	// one section offers both; the third is not covered.
	l.release(3)
	assert.Equal(t, int64(1), att1.fired.Load(), "the front party is offered")
	assert.Equal(t, int64(1), att2.fired.Load(), "the party behind the front is offered")
	assert.Zero(t, att3.fired.Load(), "the first uncovered party is not served")
	assert.True(t, d1.offered.Load())
	assert.True(t, d2.offered.Load())
	assert.False(t, d3.offered.Load())
	assert.Equal(t, int64(4), l.borrowable.Load(), "the cover rests in borrowable: nothing is delivered")
	assert.Equal(t, int64(3), l.floor.Load(), "the offered parties' needs")
	assert.Equal(t, int64(6), l.sentinel.Load(), "their needs plus the first uncovered party's")

	// The offered parties claim for themselves, in either order.
	require.True(t, d2.Claimable())
	require.Nil(t, l.claimRegistered(d2))
	require.Nil(t, l.claimRegistered(d1))
	assert.Equal(t, int64(1), l.borrowable.Load())
	assert.Equal(t, int64(3), l.sentinel.Load(), "the third party's need, one unit of it at hand")
	assert.False(t, d3.Claimable())
}

// TestLedger_ForwardedOfferDeclinesItsParty pins the forward of an offer:
// the owner could not use the cover, so the party declines, its need leaves
// the running total, and the cover is offered to the party behind it.
func TestLedger_ForwardedOfferDeclinesItsParty(t *testing.T) {
	tp := newTestPool(4)
	l := &tp.ledger

	require.Equal(t, uint64(4), l.tryReserve(4))
	l.claimPrivate(4)
	d1, att1 := registerDemandAt(tp, 1)
	d2, att2 := registerDemandAt(tp, 1)

	l.release(1)
	require.Equal(t, int64(1), att1.landed.Load(), "the front party is offered the one unit")
	require.Zero(t, att2.fired.Load())

	att1.last.Forward()
	assert.True(t, d1.declined(l), "a forwarded offer declines its party")
	assert.False(t, d1.offered.Load())
	assert.Equal(t, int64(1), att2.landed.Load(), "the cover goes to the next party")
	assert.True(t, d2.offered.Load())
	assert.Equal(t, int64(1), l.borrowable.Load())
}

// TestLedger_ArrivalPassesAFullyCoveredQueue pins the barrier's move to the
// threshold: while a party stands uncovered an arrival is refused the pot;
// once every waiting party's cover is set aside, the pot is free capacity.
func TestLedger_ArrivalPassesAFullyCoveredQueue(t *testing.T) {
	l, _ := newLedger(3)

	require.Equal(t, uint64(3), l.tryReserve(3))
	l.claimPrivate(3)
	d, att := registerDemand(l, 1)
	assert.Equal(t, uint64(0), l.tryReserve(1), "an uncovered party stands: the pot is the queue's")

	l.release(1) // covers and offers the party
	require.Equal(t, int64(1), att.fired.Load())
	assert.Equal(t, int64(0), l.sentinel.Load(), "no uncovered party stands")

	l.release(1) // nobody waiting needs it: the pot
	assert.Equal(t, int64(1), l.borrowable.Load(), "the offered party's cover stays")
	assert.Equal(t, uint64(1), l.tryReserve(1), "the arrival draws the pot beside an offered, unclaimed party")
	require.Nil(t, l.claimRegistered(d))
}

func TestLedger_BarrierGatesArrivalsWhileShortfallStands(t *testing.T) {
	l, _ := newLedger(3)

	require.Equal(t, uint64(3), l.tryReserve(3))
	l.claimPrivate(3)
	registerDemand(l, 2)

	// Pot empty, anchor set: a fresh arrival draws nothing.
	assert.Equal(t, uint64(0), l.tryReserve(1))

	// Cover the queue; the pot holds the residue and the barrier lifts:
	// a fresh arrival takes from the pot and jumps nobody.
	l.release(3)
	assert.Zero(t, l.sentinel.Load(), "nobody uncovered")
	assert.Equal(t, uint64(1), l.tryReserve(1))
}

func TestLedger_ClaimMissBecomesClaimantServedBeforeDemands(t *testing.T) {
	l, _ := newLedger(4)

	require.Equal(t, uint64(4), l.tryReserve(4))
	l.claimPrivate(4)

	// B registers; two released units cannot complete it and rest
	// borrowable. B claims before completion: the miss retires the demand
	// and registers the claimant in one section, and the claimant is now
	// the head.
	b, _ := registerDemand(l, 3)
	l.release(2)
	require.Equal(t, uint64(0), b.account.reserved.Load(), "nothing assembles in a reservation")
	require.Equal(t, int64(2), l.borrowable.Load())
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

	// One more unit with borrowable's two covers the claimant, ahead of C.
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
	// The release satisfies the front; its standing registration is
	// pending motion, so the idling epilogue defers — B keeps its balance
	// and the anchored successor waits.
	require.Equal(t, uint64(0), c.account.reserved.Load())
	assert.Zero(t, attC.fired.Load())
	assert.Equal(t, uint64(2), b.account.reserved.Load())

	// B walks away instead of claiming: the departure settles its balance
	// home by the delivery order — the departed demand funds its
	// successor, whose completion fires the one wake.
	l.depart(b, nil)
	assert.Equal(t, uint64(2), c.account.reserved.Load())
	assert.Equal(t, int64(1), attC.fired.Load())
	assert.Nil(t, l.anchor.Load())
}

// TestLedger_SatisfiedEntryBehindAnchorIsDrainable pins NO PENDING MOTION's
// position-blindness on the patient side. A satisfied conversion normally
// stands ahead of the anchor, but an earlier-seat arrival can place ahead
// of it afterward, leaving it tailward — where fund's junior pass, not the
// last-resort arm, reaches it first. Born with no wake owed, its balance is
// patient capital from either side of the anchor: the arriving
// registration's own epilogue drains it and completes the anchor — landed
// as the registrant's own attendance, so no wake fires.
func TestLedger_SatisfiedEntryBehindAnchorIsDrainable(t *testing.T) {
	l, _ := newLedger(2)

	j := NewDemand()
	ja := accountPool.Get()
	require.Equal(t, uint64(1), l.tryReserve(1))
	l.register(j, ja, 1, 1, 7)

	d := NewDemand()
	att := &countingAttendant{}
	d.attendant = att
	da := accountPool.Get()
	require.Equal(t, uint64(1), l.tryReserve(2))
	l.register(d, da, 2, 1, 3)
	assert.Equal(t, uint64(0), ja.reserved.Load(), "fund's junior pass drains the patient entry")
	assert.Equal(t, uint64(2), da.reserved.Load(), "the anchor completes in the registration's epilogue")
	assert.False(t, d.wakeOutstanding, "landed as the registrant's own attendance: nothing recorded")
	assert.Zero(t, att.fired.Load(), "the registrant's own re-check is the taker; no wake")
	assert.Same(t, j, l.anchor.Load(), "the drained holder keeps its seat and anchors, owed by delivery order")

	// The completed party's claim converts and its release repays the
	// drained holder front-first.
	require.Nil(t, l.claimRegistered(d))
	l.release(2)
	assert.Equal(t, uint64(1), ja.reserved.Load())
}

// TestLedger_WakeLandedEntryBehindAnchorIsMotion is the motion counterpart:
// a satisfied entry whose completion wake LANDED holds its cover
// (docs/plan/order-entitlement.md) — its attempt is imminent — even behind a
// senior that stands short. The owner's forward is what lets it go.
func TestLedger_WakeLandedEntryBehindAnchorIsMotion(t *testing.T) {
	tp := newTestPool(2)
	l := &tp.ledger

	// Seat 7 registers short while both units are out; a release delivers
	// its unit and the wake lands.
	require.Equal(t, 2, tp.TryReserve(2))
	l.inUse.Add(2)
	j := NewDemand()
	jAtt := &countingAttendant{}
	j.attendant = jAtt
	ja := accountPool.Get()
	tp.Register(j, ja, 1, 0, 7)
	l.overtake.Store(0) // overtaken: the release delivers rather than offers
	tp.Release(1)
	require.Equal(t, uint64(1), ja.reserved.Load())
	require.Equal(t, int64(1), jAtt.fired.Load())
	require.True(t, j.wakeOutstanding)

	// The other unit returns to the pot, and an earlier seat arrives short
	// (drawing it, one more wanted) and places ahead: the granted entry now
	// stands behind the anchor, and the registration's epilogue defers —
	// the outstanding wake is pending motion, not a drain source.
	tp.Release(1)
	d := NewDemand()
	att := &countingAttendant{}
	d.attendant = att
	da := accountPool.Get()
	require.Equal(t, 1, tp.TryReserve(2))
	tp.Register(d, da, 2, 1, 3)
	assert.Same(t, d, l.anchor.Load())
	assert.Equal(t, uint64(1), ja.reserved.Load(), "a granted-and-awaited entry holds its cover behind the anchor")
	assert.Zero(t, da.reserved.Load(), "a reservation is whole or empty")
	assert.Equal(t, int64(1), l.borrowable.Load(), "the senior's draw rests in borrowable")
	assert.Zero(t, att.fired.Load())

	// The owner forwards the wake it holds: the attempt could not convert,
	// so the section's tail resumes the walk, which completes the anchor
	// from the forfeited grant.
	jAtt.last.Forward()
	assert.False(t, j.wakeOutstanding)
	assert.Equal(t, uint64(0), ja.reserved.Load(), "the forwarded grant is patient capital again")
	assert.Equal(t, uint64(2), da.reserved.Load())
	assert.Equal(t, int64(1), att.fired.Load())
	assert.True(t, d.wakeOutstanding, "the new landing carries the obligation forward")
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

	// The exit settles: the units cover B by order — placed, since nothing
	// is in use — the residue goes home to the pot, and the account closes.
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

// A section that finds a party uncovered publishes it and then sweeps the
// pot. A release made while no uncovered party was published puts its units
// there, and with nothing in use no later release comes for the party. The
// resource is a plain semaphore: a discounting one has its stillness proof
// sweep the pot too, which here would hide a missing sweep. (The proof runs
// before the section publishes, and not while units are in use, so it does
// not close the race.)
func TestPublish_SweepsThePotForAnUncoveredParty(t *testing.T) {
	sem := &semaphore{capacity: 1}
	tp := &testPool{Pool: NewPool(sem), sem: sem}
	require.Equal(t, 1, tp.TryReserve(1), "the only unit is out")
	d, _ := registerDemandAt(tp, 1)
	require.False(t, d.Claimable())
	tp.resource.Release(1) // a release that saw no uncovered party
	tp.ResponsivenessChanged()
	assert.True(t, d.Claimable(), "a free unit stays in the pot beside a waiting party")
}

// flippingAttendant's owner becomes absent or present at every look.
type flippingAttendant struct {
	countingAttendant
	looks int
}

func (a *flippingAttendant) Absent() bool {
	a.looks++
	return a.looks%2 == 1
}

// A walk over the parties visits each one once, also when a demand's tier
// changes during the walk: an owner's presence and the epoch that ends a
// decline change without the ledger's mutex. A party the walk missed would
// not be published, and a release would pass it by.
func TestEachParty_VisitsADemandWhoseTierChangesOnce(t *testing.T) {
	for _, looks := range []int{0, 1} {
		tp := newTestPool(1)
		require.Equal(t, 1, tp.TryReserve(1))
		d, _ := registerDemandAt(tp, 1)
		d.attendant = &flippingAttendant{looks: looks}
		visits := 0
		tp.mu.Lock()
		tp.eachParty(func(*Claimant, *Demand, uint64) bool { visits++; return true })
		tp.mu.Unlock()
		assert.Equal(t, 1, visits, "looks=%d", looks)
	}
}
