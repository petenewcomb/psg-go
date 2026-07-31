// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"sync"
	"testing"

	"github.com/petenewcomb/streampool/internal/permits"
	"github.com/stretchr/testify/require"
)

// The walk tests build bare meta chains (the TestCurrentHeldPermit_Walk
// idiom) and assert forest structure while everything is live; nothing here
// recycles, so no settlement is required. The classify arm that skips a
// closed entry inside an open anchor needs settlement to fabricate and binds
// its test when the exit piece lands.

func TestEnsureAccount_SoloMetaIsRoot(t *testing.T) {
	chk := require.New(t)
	p := &permits.Pool{}
	m := &ctxMeta{}

	a := m.ensureAccount(p)
	chk.NotNil(a)
	chk.False(a.Closed())
	chk.Nil(a.Parent())

	got, anchorClosed := m.accounts.Find(p)
	chk.False(anchorClosed)
	chk.Same(a, got)

	// The second need finds the same account rather than installing another.
	chk.Same(a, m.ensureAccount(p))
}

func TestEnsureAccount_ChainInstallsTopDown(t *testing.T) {
	chk := require.New(t)
	p := &permits.Pool{}
	top := &ctxMeta{}
	mid := &ctxMeta{parent: top}
	leaf := &ctxMeta{parent: mid}

	a := leaf.ensureAccount(p)

	aTop, _ := top.accounts.Find(p)
	aMid, _ := mid.accounts.Find(p)
	chk.NotNil(aTop)
	chk.NotNil(aMid)
	chk.Nil(aTop.Parent(), "chain top is a forest root")
	chk.Same(aTop, aMid.Parent())
	chk.Same(aMid, a.Parent())
}

func TestEnsureAccount_AttachesAtOpenAncestor(t *testing.T) {
	chk := require.New(t)
	p := &permits.Pool{}
	top := &ctxMeta{}
	mid := &ctxMeta{parent: top}
	leaf := &ctxMeta{parent: mid}

	aTop := top.ensureAccount(p)
	a := leaf.ensureAccount(p)

	// The walk stopped at top's open account: mid filled in below it, and
	// top gained nothing new.
	aMid, _ := mid.accounts.Find(p)
	chk.Same(aTop, aMid.Parent())
	chk.Same(aMid, a.Parent())
	got, _ := top.accounts.Find(p)
	chk.Same(aTop, got)
}

func TestEnsureAccount_SkipsClosedAnchor(t *testing.T) {
	chk := require.New(t)
	p := &permits.Pool{}
	top := &ctxMeta{}
	mid := &ctxMeta{parent: top}
	leaf := &ctxMeta{parent: mid}

	// mid's body exited without ever opening: its anchor is closed and the
	// walk links leaf past it.
	chk.Nil(mid.accounts.Close())

	a := leaf.ensureAccount(p)
	aTop, _ := top.accounts.Find(p)
	chk.NotNil(aTop)
	chk.Same(aTop, a.Parent())

	got, anchorClosed := mid.accounts.Find(p)
	chk.Nil(got)
	chk.True(anchorClosed)
}

func TestEnsureAccount_PoolsAreIndependentForests(t *testing.T) {
	chk := require.New(t)
	p1, p2 := &permits.Pool{}, &permits.Pool{}
	top := &ctxMeta{}
	leaf := &ctxMeta{parent: top}

	a1 := leaf.ensureAccount(p1)
	a2 := leaf.ensureAccount(p2)
	chk.NotSame(a1, a2)

	t1, _ := top.accounts.Find(p1)
	t2, _ := top.accounts.Find(p2)
	chk.NotSame(t1, t2)
	chk.Same(t1, a1.Parent())
	chk.Same(t2, a2.Parent())
}

func TestEnsureAccount_SettledClaimantPanics(t *testing.T) {
	chk := require.New(t)
	m := &ctxMeta{}
	m.accounts.Close()
	chk.PanicsWithValue("streampool: ensureAccount on a settled admission",
		func() { m.ensureAccount(&permits.Pool{}) })
}

func TestEnsureAccount_ConcurrentSameMeta(t *testing.T) {
	chk := require.New(t)
	const callers = 4
	for range 100 {
		p := &permits.Pool{}
		m := &ctxMeta{}
		var wg sync.WaitGroup
		start := make(chan struct{})
		results := make([]*permits.Account, callers)
		for i := range callers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				results[i] = m.ensureAccount(p)
			}()
		}
		close(start)
		wg.Wait()
		for i := 1; i < callers; i++ {
			chk.Same(results[0], results[i])
		}
	}
}

// TestEnsureAccount_ConcurrentConverges races sibling walks that share
// ancestors: every racer must end up under the same single account per
// (meta, pool), with edges agreeing on the winners.
func TestEnsureAccount_ConcurrentConverges(t *testing.T) {
	chk := require.New(t)
	const siblings = 8
	pools := [2]*permits.Pool{{}, {}}
	for range 100 {
		top := &ctxMeta{}
		mid := &ctxMeta{parent: top}
		leaves := make([]*ctxMeta, siblings)
		for i := range leaves {
			leaves[i] = &ctxMeta{parent: mid}
		}
		results := make([][2]*permits.Account, siblings)
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := range siblings {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				for k, p := range pools {
					results[i][k] = leaves[i].ensureAccount(p)
				}
			}()
		}
		close(start)
		wg.Wait()

		for k, p := range pools {
			aTop, _ := top.accounts.Find(p)
			aMid, _ := mid.accounts.Find(p)
			chk.NotNil(aTop)
			chk.NotNil(aMid)
			chk.Nil(aTop.Parent())
			chk.Same(aTop, aMid.Parent())
			for i := range siblings {
				a := results[i][k]
				chk.Same(aMid, a.Parent())
				got, _ := leaves[i].accounts.Find(p)
				chk.Same(a, got)
			}
		}
	}
}
