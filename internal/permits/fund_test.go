// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package permits

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestFund_HeadOnly pins fund's beneficiary contract: active reassignment
// serves the demand queue's head, period — queued capital moves strictly
// toward the clock's front, and funding any other entry is a framework bug.
func TestFund_HeadOnly(t *testing.T) {
	chk := require.New(t)
	l, _ := newLedger(2)

	// Environment: the whole pot runs in-use, so registrants stand short.
	chk.Equal(uint64(2), l.tryReserve(2))
	l.inUse.Add(2)

	// A head registers short; a junior registers behind it and comes to
	// hold a unit — the transiently perturbed shape a recall for another
	// party can leave; registration itself cannot produce it, since the
	// registration transition distributes the partial draw to seniors.
	head, headAtt := registerDemand(l, 1)
	junior, _ := registerDemand(l, 1)
	junior.account.reserved.Add(1)

	l.mu.Lock()
	l.fund(head)
	l.mu.Unlock()

	chk.Equal(uint64(1), head.account.reserved.Load())
	chk.Equal(int64(1), headAtt.fired.Load(), "completion fires the attendant")
	chk.Equal(uint64(0), junior.account.reserved.Load(), "queued capital moves toward the front")
	chk.Same(junior, l.anchor.Load(), "the drained junior's shortfall republished")

	// Funding a non-head entry is a contract violation, not a request.
	l.mu.Lock()
	chk.Panics(func() { l.fund(junior) }, "fund must refuse a non-head beneficiary")
	l.mu.Unlock()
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
