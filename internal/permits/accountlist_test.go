// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package permits

import (
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

// requireRecycled asserts an account's final ref drop ran Reset: the closed
// latch every settled account carries is cleared by the recycle. Call it only
// after all goroutines that touch the account have joined, and before any Get
// can reuse the frame.
func requireRecycled(chk *require.Assertions, a *Account) {
	chk.False(a.closed.Load(), "account still referenced: recycle never ran")
}

func TestAccountList_ZeroValueIsUnopened(t *testing.T) {
	chk := require.New(t)
	var al AccountList

	a, closed := al.Find(&Pool{})
	chk.Nil(a)
	chk.False(closed)
}

func TestAccountList_InstallAndFind(t *testing.T) {
	chk := require.New(t)
	var al AccountList
	p1, p2, p3 := &Pool{}, &Pool{}, &Pool{}

	a1, closed := al.Install(p1, nil, nil)
	chk.False(closed)
	chk.NotNil(a1)
	chk.Same(p1, a1.pool)
	chk.Nil(a1.Parent())

	a2, closed := al.Install(p2, nil, nil)
	chk.False(closed)
	chk.NotSame(a1, a2)

	found, closed := al.Find(p1)
	chk.False(closed)
	chk.Same(a1, found)
	found, closed = al.Find(p2)
	chk.False(closed)
	chk.Same(a2, found)
	found, closed = al.Find(p3)
	chk.False(closed)
	chk.Nil(found)

	// A closed entry stays findable — it is the caller's skip signal, and
	// what keeps a second same-pool account from ever anchoring here.
	a1.closed.Store(true)
	found, closed = al.Find(p1)
	chk.False(closed)
	chk.Same(a1, found)

	a2.closed.Store(true)
	al.Close()
	al.Reset()
	requireRecycled(chk, a1)
	requireRecycled(chk, a2)
}

func TestAccountList_AdoptionOnSamePool(t *testing.T) {
	chk := require.New(t)
	var al AccountList
	p := &Pool{}

	// Distinct stamps prove the loser's install — stamp included — is
	// discarded whole: the adopted entry keeps the winner's.
	at1, at2 := &IdleAccounts{}, &IdleAccounts{}
	winner, closed := al.Install(p, nil, at1)
	chk.False(closed)
	chk.Same(at1, winner.idleAccounts)
	adopted, closed := al.Install(p, nil, at2)
	chk.False(closed)
	chk.Same(winner, adopted)
	chk.Same(at1, adopted.idleAccounts)

	winner.closed.Store(true)
	chk.Same(winner, al.Close())
	al.Reset()
	requireRecycled(chk, winner)
}

func TestAccountList_InstallSetsParentEdge(t *testing.T) {
	chk := require.New(t)
	var ancestor, child AccountList
	p := &Pool{}

	attach, closed := ancestor.Install(p, nil, nil)
	chk.False(closed)
	a, closed := child.Install(p, attach, nil)
	chk.False(closed)
	chk.Same(attach, a.Parent())

	// An adoption loser's transient parent-edge ref must come back: after
	// both anchors settle, the release cascade must find every ref balanced —
	// a leaked ref would keep the ancestor out of the pool.
	dup, closed := child.Install(p, attach, nil)
	chk.False(closed)
	chk.Same(a, dup)

	// The ancestor exits first: its armed ref drops, but the child's edge
	// still pins it — closing does not sever the edge (nil parent on a
	// closed account would falsely declare its ancestry closed).
	attach.closed.Store(true)
	ancestor.Close()
	ancestor.Reset()
	chk.True(attach.closed.Load(), "edge-pinned account must not recycle")

	// The child's recycle returns the edge ref and the cascade follows it up.
	a.closed.Store(true)
	child.Close()
	child.Reset()
	requireRecycled(chk, a)
	requireRecycled(chk, attach)
}

func TestAccountList_DiscardReturnsEdgeRef(t *testing.T) {
	chk := require.New(t)
	var ancestor, child AccountList
	p := &Pool{}

	attach, _ := ancestor.Install(p, nil, nil)
	winner, _ := child.Install(p, attach, nil)

	// The ancestor exits; attach survives on winner's edge alone.
	attach.closed.Store(true)
	ancestor.Close()
	ancestor.Reset()
	chk.True(attach.closed.Load())

	// A second same-pool install loses by adoption; its discard returns the
	// loser's transient edge ref without recycling attach (winner's edge
	// still pins it).
	dup, closed := child.Install(p, attach, nil)
	chk.False(closed)
	chk.Same(winner, dup)
	chk.True(attach.closed.Load())

	winner.closed.Store(true)
	child.Close()
	child.Reset()
	requireRecycled(chk, winner)
	requireRecycled(chk, attach)
}

func TestAccountList_CloseEmpty(t *testing.T) {
	chk := require.New(t)
	var al AccountList

	chk.Nil(al.Close())

	found, closed := al.Find(&Pool{})
	chk.Nil(found)
	chk.True(closed)

	a, closed := al.Install(&Pool{}, nil, nil)
	chk.Nil(a)
	chk.True(closed)

	al.Reset()
	found, closed = al.Find(&Pool{})
	chk.Nil(found)
	chk.False(closed)
}

func TestAccountList_CloseTakesChain(t *testing.T) {
	chk := require.New(t)
	var al AccountList
	p1, p2 := &Pool{}, &Pool{}

	a1, _ := al.Install(p1, nil, nil)
	a2, _ := al.Install(p2, nil, nil)

	chain := al.Close()
	entries := map[*Account]bool{}
	for a := chain; a != nil; a = a.ownerNext {
		entries[a] = true
	}
	chk.Len(entries, 2)
	chk.True(entries[a1])
	chk.True(entries[a2])

	a1.closed.Store(true)
	a2.closed.Store(true)
	al.Reset()
	requireRecycled(chk, a1)
	requireRecycled(chk, a2)
}

func TestAccountList_CloseTwicePanics(t *testing.T) {
	chk := require.New(t)
	var al AccountList

	al.Close()
	chk.PanicsWithValue("permits: account list closed twice", func() { al.Close() })
}

func TestAccountList_ResetWhileOpenPanics(t *testing.T) {
	chk := require.New(t)
	var al AccountList

	a, _ := al.Install(&Pool{}, nil, nil)
	chk.PanicsWithValue("permits: account list recycled while open", al.Reset)

	a.closed.Store(true)
	al.Close()
	al.Reset()
	requireRecycled(chk, a)
}

// TestAccountList_ConcurrentInstallAndClose races installers for a few pools
// against the owner's Close and checks the discipline's invariants: at most
// one account per pool ever publishes, every returned winner is on the taken
// chain, and installers that lost to Close report it.
func TestAccountList_ConcurrentInstallAndClose(t *testing.T) {
	chk := require.New(t)
	const rounds = 200
	const installers = 4
	pools := [3]*Pool{{}, {}, {}}

	for range rounds {
		var al AccountList
		results := make([][len(pools)]*Account, installers)
		var chain *Account
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := range installers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				for k, p := range pools {
					if a, closed := al.Install(p, nil, nil); !closed {
						results[i][k] = a
					}
				}
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			chain = al.Close()
		}()
		close(start)
		wg.Wait()

		// The chain is duplicate-free and holds at most one entry per pool.
		entries := map[*Account]bool{}
		seenPool := map[*Pool]bool{}
		n := 0
		for a := chain; a != nil; a = a.ownerNext {
			entries[a] = true
			chk.False(seenPool[a.pool], "two accounts published for one pool")
			seenPool[a.pool] = true
			n++
		}
		chk.Len(entries, n)

		// Winners agree per pool and every one of them is on the chain.
		for k, p := range pools {
			var w *Account
			for i := range installers {
				a := results[i][k]
				if a == nil {
					continue // lost to Close
				}
				if w == nil {
					w = a
				}
				chk.Same(w, a)
				chk.True(entries[a], "winner missing from the taken chain")
				chk.Same(p, a.pool)
			}
		}

		for a := chain; a != nil; a = a.ownerNext {
			a.closed.Store(true)
		}
		al.Reset()
		for a := range entries {
			requireRecycled(chk, a)
		}
	}
}
