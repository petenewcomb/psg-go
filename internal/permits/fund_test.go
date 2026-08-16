// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package permits

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFund_SeniorsDeepestFirstFrontLast(t *testing.T) {
	chk := require.New(t)
	l, _ := newLedger(3)

	// Environment: three units run in-use; two demands register short and
	// are made whole by delivery, forming a satisfied prefix.
	chk.Equal(uint64(3), l.tryReserve(3))
	l.inUse.Add(3)
	d1, att1 := registerDemand(l, 1)
	d2, att2 := registerDemand(l, 1)
	l.release(1)
	l.release(1)
	chk.Equal(int64(1), att1.fired.Load())
	chk.Equal(int64(1), att2.fired.Load())

	// The beneficiary registers short by one and walks: no juniors stand
	// behind it, so the last resort drains the deepest senior — d2 — and
	// the front is touched last.
	ben, benAtt := registerDemand(l, 1)
	l.mu.Lock()
	l.fund(ben)
	l.mu.Unlock()
	chk.Equal(uint64(1), ben.account.reserved.Load())
	chk.Equal(int64(1), benAtt.fired.Load(), "completion fires the attendant")
	chk.Equal(uint64(0), d2.account.reserved.Load(), "the deepest senior is the first last resort")
	chk.Equal(uint64(1), d1.account.reserved.Load(), "the front is touched last")
	chk.Same(d2, l.anchor.Load(), "the drained senior's shortfall reopened")

	// The beneficiary claims, runs, and releases; delivery makes the
	// drained senior whole again — its completion signal re-fires.
	chk.Nil(l.claimRegistered(ben))
	l.release(1)
	chk.Equal(uint64(1), d2.account.reserved.Load())
	chk.Equal(int64(2), att2.fired.Load(), "re-completion re-fires the completion signal")
}

func TestFund_JuniorsBeforeSeniors(t *testing.T) {
	chk := require.New(t)
	l, _ := newLedger(2)

	// Environment: two units run; a senior demand registers short and is
	// made whole by delivery.
	chk.Equal(uint64(2), l.tryReserve(2))
	l.inUse.Add(2)
	d1, att1 := registerDemand(l, 1)
	l.release(1)
	chk.Equal(int64(1), att1.fired.Load())

	// The beneficiary registers short, then a junior registers behind it
	// and comes to hold a unit — the spill qualifier's transiently
	// perturbed shape (a last-resort drain for another party landed here);
	// registration itself cannot produce it, since the registration
	// transition distributes the partial draw to seniors.
	ben, benAtt := registerDemand(l, 1)
	junior, _ := registerDemand(l, 1)
	junior.account.reserved.Add(1)

	l.mu.Lock()
	l.fund(ben)
	l.mu.Unlock()

	chk.Equal(uint64(1), ben.account.reserved.Load())
	chk.Equal(int64(1), benAtt.fired.Load())
	chk.Equal(uint64(0), junior.account.reserved.Load(), "junior demands drain before seniors")
	chk.Equal(uint64(1), d1.account.reserved.Load(), "the satisfied senior is untouched")
	chk.Same(junior, l.anchor.Load(), "the drained junior's shortfall republished")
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
