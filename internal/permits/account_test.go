// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package permits

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// The recycle asserts are the teardown settlement's tripwires: a pooled
// account returning with residue betrays a departure or abandonment bug at
// the exact seam. Each fabricated violation deliberately corrupts a frame
// the pool never gets back — the panic is the test.

func TestAccount_RecycleWhileOpenPanics(t *testing.T) {
	chk := require.New(t)
	a := accountPool.Get()
	chk.PanicsWithValue("permits: account recycled while open",
		func() { accountPool.Release(a) })
}

func TestAccount_RecycleWithNonzeroLedgerPanics(t *testing.T) {
	chk := require.New(t)
	a := accountPool.Get()
	a.closed.Store(true)
	a.reserved.Add(1)
	chk.PanicsWithValue("permits: account recycled with nonzero ledger",
		func() { accountPool.Release(a) })
}

func TestAccount_RecycleWhileQueuedPanics(t *testing.T) {
	chk := require.New(t)
	a := accountPool.Get()
	a.closed.Store(true)
	a.standing = standingDemand
	chk.PanicsWithValue("permits: account recycled while queued",
		func() { accountPool.Release(a) })
}

func TestAccount_RecycleWhileMarkedPanics(t *testing.T) {
	chk := require.New(t)
	a := accountPool.Get()
	a.closed.Store(true)
	a.marked = true
	chk.PanicsWithValue("permits: account recycled while marked",
		func() { accountPool.Release(a) })
}

func TestSettle_ClosedTwicePanics(t *testing.T) {
	chk := require.New(t)
	l, _ := newLedger(1)
	a := accountPool.Get()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.settle(a)
	chk.PanicsWithValue("permits: account closed twice", func() { l.settle(a) })
}

func TestDiscard_NonPristinePanics(t *testing.T) {
	chk := require.New(t)
	a := accountPool.Get()
	a.reserved.Add(1)
	chk.PanicsWithValue("permits: discard of a non-pristine account", a.discard)
}
