// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package permits

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestFund_FrontMostUnsatisfied pins fund's beneficiary contract: active
// reassignment serves the front-most unsatisfied demand — the entry the
// delivery order serves next — and reaches the satisfied suspended prefix
// ahead of it as sources, so a suspended holder's completed backing cannot
// pin the pool while a party behind it starves. The drained holder keeps
// its seat, anchors, and is repaid by delivery order.
func TestFund_FrontMostUnsatisfied(t *testing.T) {
	chk := require.New(t)
	l, _ := newLedger(2)

	// Environment: one unit runs in-use; the other rests in the head's
	// completed reservation while its owner is away (suspended).
	chk.Equal(uint64(2), l.tryReserve(2))
	l.inUse.Add(1)

	head, headAtt := registerDemand(l, 1)
	head.account.reserved.Add(1)
	head.suspended.Store(true)
	junior, juniorAtt := registerDemand(l, 1)

	l.mu.Lock()
	l.fund(junior)
	l.mu.Unlock()

	chk.Equal(uint64(1), junior.account.reserved.Load())
	chk.Equal(int64(1), juniorAtt.fired.Load(), "completion fires the beneficiary's attendant")
	chk.Equal(uint64(0), head.account.reserved.Load(), "the suspended prefix lends at rest")
	chk.Zero(headAtt.fired.Load())
	chk.Same(head, l.anchor.Load(), "the drained holder keeps its seat and anchors, owed by delivery order")

	// Funding a demand behind a standing shortfall is a contract violation,
	// not a request — the beneficiary is the front-most unsatisfied entry.
	l.mu.Lock()
	chk.Panics(func() { l.fund(junior) }, "fund must refuse a beneficiary behind a shortfall")
	l.mu.Unlock()
}

// TestFund_PrefixNearestFirstHeadLast pins the prefix source order: the
// satisfied suspended prefix drains nearest the beneficiary first, so the
// most senior holder is disturbed last and keeps its balance when the
// shortfall is covered earlier.
func TestFund_PrefixNearestFirstHeadLast(t *testing.T) {
	chk := require.New(t)
	l, _ := newLedger(3)

	chk.Equal(uint64(3), l.tryReserve(3))
	l.inUse.Add(1)

	head, _ := registerDemand(l, 1)
	head.account.reserved.Add(1)
	head.suspended.Store(true)
	near, _ := registerDemand(l, 1)
	near.account.reserved.Add(1)
	near.suspended.Store(true)
	ben, benAtt := registerDemand(l, 1)

	l.mu.Lock()
	l.fund(ben)
	l.mu.Unlock()

	chk.Equal(uint64(1), ben.account.reserved.Load())
	chk.Equal(int64(1), benAtt.fired.Load())
	chk.Equal(uint64(0), near.account.reserved.Load(), "the prefix drains nearest the beneficiary first")
	chk.Equal(uint64(1), head.account.reserved.Load(), "the most senior holder is disturbed last")
}

// TestFund_JuniorsBeforePrefix pins the source priority between the two
// passes: juniors behind the beneficiary drain first — they cannot advance
// before it, so that drain costs nothing in service order — and the
// satisfied suspended prefix ahead is touched only as the last resort.
func TestFund_JuniorsBeforePrefix(t *testing.T) {
	chk := require.New(t)
	l, _ := newLedger(3)

	chk.Equal(uint64(3), l.tryReserve(3))
	l.inUse.Add(1)

	head, _ := registerDemand(l, 1)
	head.account.reserved.Add(1)
	head.suspended.Store(true)
	ben, benAtt := registerDemand(l, 1)
	junior, _ := registerDemand(l, 1)
	junior.account.reserved.Add(1)

	l.mu.Lock()
	l.fund(ben)
	l.mu.Unlock()

	chk.Equal(uint64(1), ben.account.reserved.Load())
	chk.Equal(int64(1), benAtt.fired.Load())
	chk.Equal(uint64(0), junior.account.reserved.Load(), "juniors behind drain first")
	chk.Equal(uint64(1), head.account.reserved.Load(), "the prefix is the last resort")
}

// TestFund_DrainsDeepestFirst pins the source order: the drain walks
// tailward sources deepest-first, so the entries nearest the head are
// touched last and keep their balances when the shortfall is covered
// earlier.
func TestFund_DrainsDeepestFirst(t *testing.T) {
	chk := require.New(t)
	l, _ := newLedger(3)

	// Environment: the whole pot runs in-use, so registrants stand short.
	chk.Equal(uint64(3), l.tryReserve(3))
	l.inUse.Add(3)

	head, headAtt := registerDemand(l, 1)
	near, _ := registerDemand(l, 1)
	deep, _ := registerDemand(l, 1)
	near.account.reserved.Add(1)
	deep.account.reserved.Add(1)

	l.mu.Lock()
	l.fund(head)
	l.mu.Unlock()

	chk.Equal(uint64(1), head.account.reserved.Load())
	chk.Equal(int64(1), headAtt.fired.Load())
	chk.Equal(uint64(0), deep.account.reserved.Load(), "the deepest source drains first")
	chk.Equal(uint64(1), near.account.reserved.Load(), "sources nearest the head are touched last")
}

// TestFund_RequiresEmptyClaimantQueue pins fund's entry contract: it runs
// only while the claimant queue is empty (its sole caller is the stillness
// evaluation's demand branch, which a standing front claimant preempts), and
// it asserts as much on entry.
func TestFund_RequiresEmptyClaimantQueue(t *testing.T) {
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

	ben, _ := registerDemand(l, 1)
	l.mu.Lock()
	chk.Panics(func() { l.fund(ben) }, "fund must refuse to run past a standing claimant")
	l.mu.Unlock()
}
