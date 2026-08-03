// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package permits

import (
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

// newLinked draws an account homed in p under parent, taking the real edge
// ref an Install would.
func newLinked(p *Pool, parent *Account) *Account {
	a := accountPool.Get()
	a.pool = p
	if parent != nil {
		parent.AddRef()
		a.parent.Store(parent)
	}
	return a
}

// settleAndRelease is the teardown stand-in for an account's own exit: close
// it and drop its armed ref, cascading whatever that frees.
func settleAndRelease(a *Account) {
	a.closed.Store(true)
	releaseAccount(a)
}

func TestSplice_ToOpenAncestor(t *testing.T) {
	chk := require.New(t)
	var l ledger
	p := &Pool{}
	o := newLinked(p, nil)
	c1 := newLinked(p, o)
	x := newLinked(p, c1)
	c1.closed.Store(true)

	l.mu.Lock()
	l.splice(x)
	l.mu.Unlock()
	chk.Same(o, x.Parent())
	chk.Same(o, c1.Parent(), "a run below a live ancestor is not severed")

	// Once per closure per child: the re-spliced edge is open, so a second
	// call is a no-op.
	l.mu.Lock()
	l.splice(x)
	l.mu.Unlock()
	chk.Same(o, x.Parent())

	// x's edge came off c1 at the splice, so c1 recycles on its armed ref
	// alone, cascading its own edge ref back to o.
	releaseAccount(c1)
	requireRecycled(chk, c1)
	settleAndRelease(x)
	requireRecycled(chk, x)
	settleAndRelease(o)
	requireRecycled(chk, o)
}

func TestSplice_ToNilSeversRun(t *testing.T) {
	chk := require.New(t)
	var l ledger
	p := &Pool{}
	c2 := newLinked(p, nil)
	c1 := newLinked(p, c2)
	x := newLinked(p, c1)
	c1.closed.Store(true)
	c2.closed.Store(true)

	l.mu.Lock()
	l.splice(x)
	l.mu.Unlock()
	chk.Nil(x.Parent(), "proven-dead ancestry roots the claimant")
	chk.Nil(c1.Parent(), "the traversed run carries the memo")
	chk.Nil(c2.Parent())

	// The sever released the intra-run edge refs, so each account recycles
	// on its armed ref alone.
	releaseAccount(c1)
	requireRecycled(chk, c1)
	releaseAccount(c2)
	requireRecycled(chk, c2)
	settleAndRelease(x)
	requireRecycled(chk, x)
}

func TestSplice_NoOpWhenAttached(t *testing.T) {
	chk := require.New(t)
	var l ledger
	p := &Pool{}
	o := newLinked(p, nil)
	x := newLinked(p, o)
	root := newLinked(p, nil)

	l.mu.Lock()
	l.splice(x) // open parent: attached
	l.splice(root)
	l.mu.Unlock()
	chk.Same(o, x.Parent())
	chk.Nil(root.Parent())

	settleAndRelease(x)
	settleAndRelease(o)
	settleAndRelease(root)
	requireRecycled(chk, o)
	requireRecycled(chk, root)
}

func TestSplice_StragglerStopsAtMemo(t *testing.T) {
	chk := require.New(t)
	var l ledger
	p := &Pool{}
	c2 := newLinked(p, nil)
	c1 := newLinked(p, c2)
	x := newLinked(p, c1)
	y := newLinked(p, c1)
	c1.closed.Store(true)
	c2.closed.Store(true)

	// x proves the dead end and leaves the memo behind.
	l.mu.Lock()
	l.splice(x)
	l.mu.Unlock()
	chk.Nil(c1.Parent(), "memo in place before the straggler arrives")

	// y's walk enters c1, reads the memo, and roots itself in one hop.
	l.mu.Lock()
	l.splice(y)
	l.mu.Unlock()
	chk.Nil(y.Parent())

	releaseAccount(c1)
	requireRecycled(chk, c1)
	releaseAccount(c2)
	requireRecycled(chk, c2)
	settleAndRelease(x)
	settleAndRelease(y)
	requireRecycled(chk, x)
	requireRecycled(chk, y)
}

func TestSever_PanicsOnOpenAccount(t *testing.T) {
	chk := require.New(t)
	var l ledger
	o := newLinked(&Pool{}, nil)

	chk.PanicsWithValue("permits: sever crossed an open account", func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.sever(o)
	})
	settleAndRelease(o)
}

// TestSplice_ConcurrentWithStashDrops races mutex-held splices over a shared
// dead run against the lock-free armed-ref drops of the run's own metas
// recycling — the exact overlap the atomic parent edge exists for.
func TestSplice_ConcurrentWithStashDrops(t *testing.T) {
	chk := require.New(t)
	const children = 8
	for range 200 {
		var l ledger
		p := &Pool{}
		c2 := newLinked(p, nil)
		c1 := newLinked(p, c2)
		xs := make([]*Account, children)
		for i := range xs {
			xs[i] = newLinked(p, c1)
		}
		c1.closed.Store(true)
		c2.closed.Store(true)

		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := range xs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				l.mu.Lock()
				l.splice(xs[i])
				l.mu.Unlock()
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			// The run's own exits: armed refs drop while splices run.
			releaseAccount(c1)
			releaseAccount(c2)
		}()
		close(start)
		wg.Wait()

		for i := range xs {
			chk.Nil(xs[i].Parent())
			settleAndRelease(xs[i])
			requireRecycled(chk, xs[i])
		}
		requireRecycled(chk, c1)
		requireRecycled(chk, c2)
	}
}
