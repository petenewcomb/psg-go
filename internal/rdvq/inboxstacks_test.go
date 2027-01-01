// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package rdvq

import (
	"math/bits"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// pushWith pushes ib while the stacks named by busy are locked, so that the
// push must pass over them.
func pushWith(s *inboxStacks[int], ib *inbox[int], busy ...int) {
	for _, i := range busy {
		s.stack(i).mu.Lock()
	}
	s.push(ib)
	for _, i := range busy {
		s.stack(i).mu.Unlock()
	}
}

// waitingInbox returns a registered inbox, as a receiver pushes it.
func waitingInbox() *inbox[int] {
	ib := &inbox[int]{}
	if !ib.register(0) {
		panic("a new inbox is free at generation 0")
	}
	return ib
}

func TestInboxStacks_StackIndexing(t *testing.T) {
	chk := require.New(t)
	var s inboxStacks[int]
	s.init()
	for i := range 100 {
		s.installSegment(bits.Len(uint(i+1)) - 1)
		chk.Equal(i, s.stack(i).index)
	}
}

// A single stack is exactly LIFO.
func TestInboxStacks_LIFOAtWidthOne(t *testing.T) {
	chk := require.New(t)
	var s inboxStacks[int]
	s.init()
	a, b := waitingInbox(), waitingInbox()
	s.push(a)
	s.push(b)
	ib, _, ok := s.take(false)
	chk.True(ok)
	chk.Same(b, ib)
	ib, _, ok = s.take(false)
	chk.True(ok)
	chk.Same(a, ib)
	_, _, ok = s.take(false)
	chk.False(ok)
}

// A single stack is exactly FIFO if the oldest is taken.
func TestInboxStacks_FIFOAtWidthOne(t *testing.T) {
	chk := require.New(t)
	var s inboxStacks[int]
	s.init()
	a, b, c := waitingInbox(), waitingInbox(), waitingInbox()
	s.push(a)
	s.push(b)
	s.push(c)
	chk.True(s.remove(b))
	for _, want := range []*inbox[int]{a, c} {
		ib, _, ok := s.take(true)
		chk.True(ok)
		chk.Same(want, ib)
	}
	_, _, ok := s.take(true)
	chk.False(ok)
}

// The width grows only when every stack is locked, and the push lands on the
// new stack.
func TestInboxStacks_GrowsWhenAllLocked(t *testing.T) {
	chk := require.New(t)
	var s inboxStacks[int]
	s.init()
	a := waitingInbox()
	s.push(a)
	chk.EqualValues(1, s.width.Load())
	chk.Same(s.stack(0), a.stack)

	b := waitingInbox()
	pushWith(&s, b, 0)
	chk.EqualValues(2, s.width.Load())
	chk.Same(s.stack(1), b.stack)

	c := waitingInbox()
	pushWith(&s, c, 0, 1)
	chk.EqualValues(3, s.width.Load())
	chk.Same(s.stack(2), c.stack)
}

// A push prefers the lower half, then the spill zone in order, before growing.
func TestInboxStacks_PushPrefersLowerHalf(t *testing.T) {
	chk := require.New(t)
	var s inboxStacks[int]
	s.init()
	pushWith(&s, waitingInbox(), 0)
	pushWith(&s, waitingInbox(), 0, 1)
	pushWith(&s, waitingInbox(), 0, 1, 2)
	chk.EqualValues(4, s.width.Load()) // lower half [0, 2), spill zone [2, 4)

	for range 20 {
		ib := waitingInbox()
		s.push(ib)
		chk.Less(ib.stack.index, 2)
		chk.True(s.remove(ib))
	}
	ib := waitingInbox()
	pushWith(&s, ib, 0, 1)
	chk.Equal(2, ib.stack.index)
	chk.EqualValues(4, s.width.Load())
}

// A take drains the spill zone before the lower half.
func TestInboxStacks_TakeSpillFirst(t *testing.T) {
	chk := require.New(t)
	var s inboxStacks[int]
	s.init()
	low := waitingInbox()
	s.push(low)
	spill := waitingInbox()
	pushWith(&s, spill, 0)
	chk.EqualValues(2, s.width.Load())

	ib, _, ok := s.take(false)
	chk.True(ok)
	chk.Same(spill, ib)
	ib, _, ok = s.take(false)
	chk.True(ok)
	chk.Same(low, ib)
}

// A take does not miss while a non-empty stack is locked: it scans again.
func TestInboxStacks_TakeWaitsOutLockedStack(t *testing.T) {
	chk := require.New(t)
	var s inboxStacks[int]
	s.init()
	ib := waitingInbox()
	s.push(ib)
	s.stack(0).mu.Lock()

	got := make(chan *inbox[int], 1)
	go func() {
		taken, _, ok := s.take(false)
		if !ok {
			taken = nil
		}
		got <- taken
	}()
	select {
	case <-got:
		chk.Fail("take returned while the only non-empty stack was locked")
	case <-time.After(20 * time.Millisecond):
	}
	s.stack(0).mu.Unlock()
	chk.Same(ib, <-got)
}

// A take that finds a stack locked lets the lock's holder run when no other
// processor can.
func TestInboxStacks_TakeYieldsToLockHolder(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	var s inboxStacks[int]
	s.init()
	late := 0
	for range 100 {
		ib := waitingInbox()
		s.push(ib)
		s.stack(0).mu.Lock()
		var held time.Duration
		start := time.Now()
		go func() {
			held = time.Since(start)
			s.stack(0).mu.Unlock()
		}()
		_, _, ok := s.take(true)
		require.True(t, ok)
		if held > 5*time.Millisecond {
			late++
		}
	}
	require.Less(t, late, 50, "the holder had to wait for a preemption")
}

// The top stack is retired only after it has been empty for the delay, and a
// retirement continues down through every stack that qualifies. Stack 0 is
// never retired.
func TestInboxStacks_ShrinkAfterDelay(t *testing.T) {
	chk := require.New(t)
	var s inboxStacks[int]
	s.init()
	ibs := make([]*inbox[int], 4)
	busy := make([]int, 0, len(ibs))
	for i := range ibs {
		ibs[i] = waitingInbox()
		pushWith(&s, ibs[i], busy...)
		busy = append(busy, i)
	}
	chk.EqualValues(4, s.width.Load())
	for _, ib := range ibs[1:] {
		chk.True(s.remove(ib))
	}

	// Stack 0 still holds an inbox, so the take succeeds; its scan saw the top
	// empty, but not for long enough.
	ib, _, ok := s.take(false)
	chk.True(ok)
	chk.Same(ibs[0], ib)
	chk.EqualValues(4, s.width.Load())

	time.Sleep(2 * inboxStackShrinkDelay)
	_, _, ok = s.take(false)
	chk.False(ok)
	chk.EqualValues(1, s.width.Load())
}

// A stack that emptied recently is not retired even if it was empty before.
func TestInboxStacks_ShrinkUsesLatestEmptying(t *testing.T) {
	chk := require.New(t)
	var s inboxStacks[int]
	s.init()
	pushWith(&s, waitingInbox(), 0)
	chk.EqualValues(2, s.width.Load())
	_, _, ok := s.take(false)
	chk.True(ok)
	time.Sleep(2 * inboxStackShrinkDelay)

	ib := waitingInbox()
	pushWith(&s, ib, 0)
	chk.Same(s.stack(1), ib.stack)
	chk.True(s.remove(ib))
	_, _, ok = s.take(false)
	chk.False(ok)
	chk.EqualValues(2, s.width.Load())
}

// A receiver's removal finds its inbox on the stack it was pushed onto, and a
// removal after a sender's take reports that the sender won.
func TestInboxStacks_Remove(t *testing.T) {
	chk := require.New(t)
	var s inboxStacks[int]
	s.init()
	a, b := waitingInbox(), waitingInbox()
	s.push(a)
	pushWith(&s, b, 0)
	chk.True(s.remove(b))
	chk.False(s.remove(b))
	chk.True(s.stack(1).empty.Load())

	ib, _, ok := s.take(false)
	chk.True(ok)
	chk.Same(a, ib)
	chk.False(s.remove(a))
	chk.True(s.isEmpty())
}
