// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package permits

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAttachments_ShiftDebt(t *testing.T) {
	l, _ := newLedger(6)

	// Inner lender L lent 2 away; ancestor U holds margin 3.
	require.Equal(t, uint64(6), l.tryReserve(6))
	inner := accountPool.Get()
	inner.reserved.Add(2)
	ancestor := accountPool.Get()
	ancestor.reserved.Add(3)
	borrower := accountPool.Get()
	l.mu.Lock()
	require.Equal(t, uint64(1), l.borrow(inner, borrower, 1))
	require.Equal(t, uint64(1), l.borrow(inner, borrower, 1)) // second unit: drains the last of inner's reserve
	l.mu.Unlock()
	require.Equal(t, uint64(2), inner.lent)
	require.Equal(t, int64(2), l.loansOutstanding.Load())

	// Normalization shifts the debt up: the ancestor's margin makes the
	// inner lender whole and the ancestor becomes lender-of-record; the
	// pool-wide loan count is unchanged (reassignment, never a fresh grant).
	l.mu.Lock()
	shifted := l.shiftDebt(inner, ancestor, 2)
	l.mu.Unlock()
	assert.Equal(t, uint64(2), shifted)
	assert.Equal(t, uint64(0), inner.lent)
	assert.Equal(t, uint64(2), inner.reserved.Load())
	assert.Equal(t, uint64(1), ancestor.reserved.Load())
	assert.Equal(t, uint64(2), ancestor.lent)
	assert.Equal(t, int64(2), l.loansOutstanding.Load())

	// The shift caps at available margin and standing debt.
	l.mu.Lock()
	assert.Equal(t, uint64(0), l.shiftDebt(inner, ancestor, 5), "no inner debt remains")
	l.mu.Unlock()
}
