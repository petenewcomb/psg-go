// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package permits

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWalk_AnchorOrderAndReopenedShortfall(t *testing.T) {
	chk := require.New(t)
	l, _ := newLedger(4)
	var at IdleAccounts

	// Environment: a parked lender holds 2, two units run in-use.
	chk.Equal(uint64(4), l.tryReserve(4))
	lender := accountPool.Get()
	lender.reserved.Add(2)
	l.inUse.Add(2)

	// Two demands register short and are made whole by delivery.
	d1, att1 := registerDemand(l, 1)
	d2, att2 := registerDemand(l, 1)
	l.release(1)
	l.release(1)
	chk.Equal(int64(1), att1.fired.Load())
	chk.Equal(int64(1), att2.fired.Load())

	l.mu.Lock()
	l.addPostponedAccount(&at, d1.account, d1)
	l.addPostponedAccount(&at, d2.account, d2)
	e := l.addParkedAccount(&at, lender)
	l.mu.Unlock()

	// The beneficiary registers short by 3 and walks: free credit first —
	// the parked account's 2 — then the last-resort seniors, deepest first: d2
	// drained for the remainder, d1 (nearest the front) untouched.
	ben, benAtt := registerDemand(l, 3)
	ben.account.idleAccounts = &at
	l.mu.Lock()
	l.borrowFor(ben)
	l.mu.Unlock()
	chk.Equal(uint64(3), ben.account.reserved.Load())
	chk.Equal(int64(1), benAtt.fired.Load(), "completion fires the attendant")
	chk.Equal(uint64(0), lender.reserved.Load(), "free credit drains first")
	chk.Equal(uint64(2), lender.lent, "an unqueued lender records the receivable")
	chk.Equal(uint64(0), d2.account.reserved.Load(), "the deepest senior is the first last resort")
	chk.Equal(uint64(0), d2.account.lent, "a queued source lends without a receivable")
	chk.Equal(uint64(1), d1.account.reserved.Load(), "the front is touched last")
	chk.Equal(int64(2), l.loansOutstanding.Load())
	chk.NotNil(l.anchor.Load(), "the drained senior's shortfall reopened")
	chk.False(d1.account.marked || d2.account.marked || lender.marked, "marks cleared")

	// The beneficiary claims, runs, and releases; delivery makes the
	// drained senior whole again — its completion signal re-fires — while
	// the parked lender's receivable stands (queue members outrank it).
	chk.Nil(l.claimRegistered(ben))
	l.release(3)
	chk.Equal(uint64(1), d2.account.reserved.Load())
	chk.Equal(int64(2), att2.fired.Load(), "re-completion re-fires the completion signal")
	chk.Equal(uint64(2), lender.lent)

	// The lender departs without returning: its receivable is abandoned.
	l.mu.Lock()
	l.settle(lender)
	l.mu.Unlock()
	chk.Equal(uint64(0), lender.lent)
	chk.Equal(int64(0), l.loansOutstanding.Load())

	l.mu.Lock()
	l.removeIdleAccount(&at, e)
	l.mu.Unlock()
	chk.False(at.Empty(), "postponed listings remain")
}

func TestWalk_JuniorsBeforeParkedLenders(t *testing.T) {
	chk := require.New(t)
	l, _ := newLedger(6)
	p := &Pool{}
	var at IdleAccounts

	// Environment: two units run, a parked ancestor holds two, and two sit
	// in an arrival's private draw taken before the beneficiary registered.
	chk.Equal(uint64(6), l.tryReserve(6))
	l.inUse.Add(2)
	h := newLinked(p, nil)
	h.reserved.Add(2)
	h.idleAccounts = &at

	// The beneficiary registers first (short 3), chained under the parked
	// ancestor.
	ben := NewDemand()
	benAtt := &countingAttendant{}
	ben.attendant = benAtt
	benAcct := newLinked(p, h)
	l.register(ben, benAcct, 3, 0)

	// A junior holding units while its senior stands short is the spill
	// qualifier's transiently-perturbed shape (an in-subtree borrow landed
	// here); registration itself can no longer produce it, since the
	// registration transition distributes the partial draw to seniors.
	junior := NewDemand()
	jAcct := accountPool.Get()
	l.register(junior, jAcct, 2, 0)
	jAcct.reserved.Add(2)
	l.mu.Lock()
	l.addPostponedAccount(&at, jAcct, junior)
	l.mu.Unlock()

	l.mu.Lock()
	l.borrowFor(ben)
	l.mu.Unlock()

	chk.Equal(uint64(3), benAcct.reserved.Load())
	chk.Equal(int64(1), benAtt.fired.Load())
	chk.Equal(uint64(0), jAcct.reserved.Load(), "junior demands drain before parked margin")
	chk.Equal(uint64(0), jAcct.lent)
	chk.Equal(uint64(1), h.reserved.Load(), "parked margin supplies only the remainder")
	chk.Equal(uint64(1), h.lent)
	chk.Same(junior, l.anchor.Load(), "the drained junior's shortfall republished")
}

func TestWalk_OutermostMarginFirst(t *testing.T) {
	chk := require.New(t)
	l, _ := newLedger(3)
	p := &Pool{}

	chk.Equal(uint64(3), l.tryReserve(3))
	top := newLinked(p, nil)
	top.reserved.Add(1)
	mid := newLinked(p, top)
	mid.reserved.Add(1)
	l.inUse.Add(1)

	d := NewDemand()
	a := newLinked(p, mid)
	l.register(d, a, 1, 0)
	l.mu.Lock()
	l.borrowFor(d)
	l.mu.Unlock()

	chk.Equal(uint64(1), a.reserved.Load())
	chk.Equal(uint64(0), top.reserved.Load(), "outermost margin first")
	chk.Equal(uint64(1), top.lent)
	chk.Equal(uint64(1), mid.reserved.Load(), "inner margin untouched")
	chk.Equal(uint64(0), mid.lent)
}

// TestWalk_ClaimantsAreLastResort pins the claimant class from both sides:
// a claiming chain hop's residue is skipped by the free pass, and when the
// last resort does drain it, the front claimant's recall — which runs at
// every walk's end — reclaims the units immediately, because a front
// claimant outranks every demand. The beneficiary's transient completion
// wake is the legal drain-intervened miss.
func TestWalk_ClaimantsAreLastResort(t *testing.T) {
	chk := require.New(t)
	l, _ := newLedger(4)
	p := &Pool{}
	var at IdleAccounts

	// A registered arrival with a partial draw misses its claim and parks
	// as a claimant carrying its residue; delivery then makes it whole but
	// it has not yet converted (its goroutine hasn't finished the claim).
	chk.Equal(uint64(4), l.tryReserve(4))
	l.inUse.Add(1)
	lender := accountPool.Get()
	lender.reserved.Add(2)
	hc := newLinked(p, nil)
	dc := NewDemand()
	l.register(dc, hc, 2, 1)
	c := l.claimRegistered(dc)
	chk.NotNil(c)
	l.release(1)
	chk.Equal(uint64(0), hc.shortfall(c.weight), "the claimant is whole, awaiting conversion")

	// First beneficiary: free parked credit suffices; the claiming hop's
	// residue is untouched.
	l.mu.Lock()
	e := l.addParkedAccount(&at, lender)
	l.mu.Unlock()
	ben1 := NewDemand()
	att1 := &countingAttendant{}
	ben1.attendant = att1
	a1 := newLinked(p, hc)
	l.register(ben1, a1, 2, 0)
	a1.idleAccounts = &at
	l.mu.Lock()
	l.borrowFor(ben1)
	l.mu.Unlock()
	chk.Equal(uint64(2), a1.reserved.Load())
	chk.Equal(int64(1), att1.fired.Load())
	chk.Equal(uint64(2), hc.reserved.Load(), "claiming residue skipped while free credit stands")
	chk.Equal(uint64(2), lender.lent)

	// Second beneficiary: free credit is exhausted, so the claimant's
	// reservation is drained as the last resort — and the walk-end recall
	// pulls the units straight back to the front claimant. The completion
	// signal fired; the woken retry's miss is the drain-intervened case.
	ben2 := NewDemand()
	att2 := &countingAttendant{}
	ben2.attendant = att2
	a2 := newLinked(p, hc)
	l.register(ben2, a2, 2, 0)
	l.mu.Lock()
	l.borrowFor(ben2)
	l.mu.Unlock()
	chk.Equal(int64(1), att2.fired.Load(), "completion fired before the recall intervened")
	chk.Equal(uint64(0), a2.reserved.Load(), "the front claimant's recall reclaims immediately")
	chk.Equal(uint64(2), hc.reserved.Load())
	chk.Equal(uint64(0), hc.lent, "a queued claimant lends without a receivable")
	chk.Same(ben2, l.anchor.Load())
	_ = e
}

func TestWalk_CrossPoolRegistrationSource(t *testing.T) {
	chk := require.New(t)
	l, _ := newLedger(3)
	var at IdleAccounts

	// A below-prefix holder: its demand stands at another pool, its units
	// here sit reserved at an unqueued account, listed by a cross-pool
	// postponed arm on the wave anchor.
	chk.Equal(uint64(3), l.tryReserve(3))
	holder := accountPool.Get()
	holder.reserved.Add(3)
	otherPoolDemand := NewDemand()
	l.mu.Lock()
	l.addPostponedAccount(&at, holder, otherPoolDemand)
	l.mu.Unlock()

	ben, att := registerDemand(l, 3)
	ben.account.idleAccounts = &at
	l.mu.Lock()
	l.borrowFor(ben)
	l.mu.Unlock()

	chk.Equal(uint64(3), ben.account.reserved.Load())
	chk.Equal(int64(1), att.fired.Load())
	chk.Equal(uint64(0), holder.reserved.Load())
	chk.Equal(uint64(3), holder.lent, "an unqueued holder records the receivable")
	chk.Equal(int64(3), l.loansOutstanding.Load())

	// Departure abandonment: the vanished lender's receivable zeroes.
	l.mu.Lock()
	l.settle(holder)
	l.mu.Unlock()
	chk.Equal(int64(0), l.loansOutstanding.Load())
}

func TestWalk_SeversTrailingClosedRun(t *testing.T) {
	chk := require.New(t)
	l, _ := newLedger(2)
	p := &Pool{}

	// The chain above the live hop is a closed run to the root; the walk
	// proves it terminal and memoizes it, leaving the straggler edge into
	// the run standing (its answer is the memo).
	chk.Equal(uint64(2), l.tryReserve(2))
	c2 := newLinked(p, nil)
	c1 := newLinked(p, c2)
	h := newLinked(p, c1)
	h.reserved.Add(2)
	c1.closed.Store(true)
	c2.closed.Store(true)

	d := NewDemand()
	a := newLinked(p, h)
	l.register(d, a, 1, 0)
	l.mu.Lock()
	l.borrowFor(d)
	l.mu.Unlock()

	chk.Equal(uint64(1), a.reserved.Load(), "borrowed from the live hop below the run")
	chk.Equal(uint64(1), h.lent)
	chk.Nil(c1.Parent(), "the trailing run is memoized")
	chk.Nil(c2.Parent())
	chk.Same(c1, h.Parent(), "the straggler edge into the run stands")
}

func TestWalk_NormalizationShiftsDebtUp(t *testing.T) {
	chk := require.New(t)
	l, _ := newLedger(4)
	p := &Pool{}

	// Pre-existing inner debt: mid lent its only unit away earlier.
	chk.Equal(uint64(4), l.tryReserve(4))
	top := newLinked(p, nil)
	top.reserved.Add(2)
	mid := newLinked(p, top)
	mid.reserved.Add(1)
	borrower := accountPool.Get()
	l.mu.Lock()
	chk.Equal(uint64(1), l.borrow(mid, borrower, 1))
	l.mu.Unlock()
	l.inUse.Add(1)

	d := NewDemand()
	a := newLinked(p, mid)
	l.register(d, a, 1, 0)
	l.mu.Lock()
	l.borrowFor(d)
	l.mu.Unlock()

	// The walk borrowed outermost (top), and the unwind re-homed mid's
	// receivable onto top's remaining margin: the inner lender is whole
	// again, the outermost is lender-of-record for both units, and the
	// pool-wide loan count reflects reassignment, not a fresh grant.
	chk.Equal(uint64(1), a.reserved.Load())
	chk.Equal(uint64(0), mid.lent)
	chk.Equal(uint64(1), mid.reserved.Load())
	chk.Equal(uint64(0), top.reserved.Load())
	chk.Equal(uint64(2), top.lent)
	chk.Equal(int64(2), l.loansOutstanding.Load())
}
