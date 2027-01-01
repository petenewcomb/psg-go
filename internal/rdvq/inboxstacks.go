// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package rdvq

import (
	"math/bits"
	"math/rand/v2"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/cpu"

	"github.com/petenewcomb/streampool/internal/dll"
)

// inboxStackShrinkDelay is how long the top stack of an inboxStacks must stay
// empty before a sender may retire it. It trades the per-pop cost of reading
// one more empty flag against the cost of a wrong retirement followed by a
// regrowth (every core reloads the width).
const inboxStackShrinkDelay = 10 * time.Millisecond

// inboxEpoch anchors the stacks' emptying stamps. time.Since reads only the
// monotonic clock.
var inboxEpoch = time.Now()

func inboxClock() int64 { return int64(time.Since(inboxEpoch)) }

// inboxStacks is the sharded collection of waiting receiver inboxes: a growable
// array of stacks, each with its own mutex, so that receivers registering and
// senders taking at the same time mostly lock different stacks.
//
// The active width W is the number of stacks in use. Every linked inbox is on
// a stack with index below W. A receiver pushes onto a stack in the lower half
// [0, ceil(W/2)) that it can lock without waiting, starting at a random index;
// if all are locked it tries the spill zone [ceil(W/2), W) in order; if all of
// those are locked too, it grows W by one and pushes onto the new stack. W
// therefore grows only while every stack is busy at once, and tracks the peak
// concurrency of the collection.
//
// A sender scans for a non-empty stack in pairs, spill zone first, so the
// spill zone drains by consumption. It takes from the back of the first stack
// it can lock. It reports a miss only after a scan in which every stack's
// empty flag read true, so a stack that stays non-empty through the whole scan
// is always found.
//
// A stack other than stack 0 records when it last became empty. A sender whose
// scan finds the top stack empty for longer than inboxStackShrinkDelay retires
// it, and continues down while the new top qualifies too. Because receivers
// prefer the lower half, the upper half empties when load falls, and W halves
// about once per delay.
//
// The trait picks the end of a stack that a sender takes from: the back, a true
// stack (inboxStackTrait), or the front, a FIFO (inboxShardedQueueTrait).
//
// Stacks never move once allocated, as a linked inbox's links name its stack.
// Storage is a directory of segments: segment k holds 2^k stacks. Segments are
// never freed.
type inboxStacks[T any] struct {
	width    atomic.Int64
	segments [bits.UintSize]atomic.Pointer[inboxSegment[T]]
}

type inboxSegment[T any] struct {
	stacks []inboxStack[T]
}

// inboxStack is one stack of an inboxStacks: an intrusive list of waiting
// inboxes guarded by mu, with the back as the top.
type inboxStack[T any] struct {
	mu      sync.Mutex
	waiting dll.List[*inbox[T]]
	// empty is a lock-free snapshot of whether waiting is empty.
	empty atomic.Bool
	// emptiedAt is the inboxClock time at which waiting last became empty,
	// written under mu. Stack 0 is never retired and never stamped.
	emptiedAt atomic.Int64
	index     int
	_         cpu.CacheLinePad
}

func (s *inboxStacks[T]) init() {
	s.installSegment(0)
	s.width.Store(1)
}

// stack returns the stack at index i, whose segment must be installed.
func (s *inboxStacks[T]) stack(i int) *inboxStack[T] {
	k := bits.Len(uint(i+1)) - 1
	return &s.segments[k].Load().stacks[i+1-(1<<k)]
}

// installSegment ensures segment k is installed.
func (s *inboxStacks[T]) installSegment(k int) {
	if s.segments[k].Load() != nil {
		return
	}
	seg := &inboxSegment[T]{stacks: make([]inboxStack[T], 1<<k)}
	for j := range seg.stacks {
		seg.stacks[j].index = 1<<k - 1 + j
		seg.stacks[j].empty.Store(true)
	}
	s.segments[k].CompareAndSwap(nil, seg)
}

// push links ib onto a stack and records that stack in ib.
func (s *inboxStacks[T]) push(ib *inbox[T]) {
	for {
		st := s.lockForPush()
		if st == nil {
			continue
		}
		// A sender may have retired this stack since it was chosen.
		if int64(st.index) >= s.width.Load() {
			st.mu.Unlock()
			continue
		}
		ib.stack = st
		st.waiting.PushBack(ib)
		st.empty.Store(false)
		st.mu.Unlock()
		return
	}
}

// lockForPush locks and returns a stack for a push: one in the lower half that
// is free, else one in the spill zone, else a new stack at the old width. It
// returns nil if the width changed under a grow.
func (s *inboxStacks[T]) lockForPush() *inboxStack[T] {
	w := int(s.width.Load())
	half, start := lowerHalf(w)
	for j := range half {
		i := start + j
		if i >= half {
			i -= half
		}
		if st := s.stack(i); st.mu.TryLock() {
			return st
		}
	}
	for i := half; i < w; i++ {
		if st := s.stack(i); st.mu.TryLock() {
			return st
		}
	}
	s.installSegment(bits.Len(uint(w+1)) - 1)
	if !s.width.CompareAndSwap(int64(w), int64(w+1)) {
		return nil
	}
	st := s.stack(w)
	st.mu.Lock()
	return st
}

// lowerHalf returns the size ceil(w/2) of the lower half at width w and a
// random start index within it.
func lowerHalf(w int) (half, start int) {
	half = w - w>>1
	if half > 1 {
		start = rand.IntN(half) //nolint:gosec // spreading, not secrecy
	}
	return half, start
}

type inboxTakeResult int

const (
	inboxTakeEmpty inboxTakeResult = iota
	inboxTakeBusy
	inboxTakeDone
)

// take unlinks a waiting inbox of some stack, the oldest there if oldest is set
// and else the newest, and returns it with its
// registration's generation (see inboxList.take for an inbox that is linked
// but not waiting). It returns false only after a scan in which every stack
// read empty.
func (s *inboxStacks[T]) take(oldest bool) (*inbox[T], uint64, bool) {
	for {
		w := int(s.width.Load())
		half, start := lowerHalf(w)
		busy, topEmpty := false, false
		for j := range half {
			i := start + j
			if i >= half {
				i -= half
			}
			// The spill stack of the pair first, then its lower-half partner.
			for _, k := range [2]int{half + i, i} {
				if k >= w {
					continue
				}
				ib, gen, r := s.stack(k).tryTake(oldest)
				switch r {
				case inboxTakeDone:
					if topEmpty {
						s.shrink(w)
					}
					return ib, gen, true
				case inboxTakeBusy:
					busy = true
				case inboxTakeEmpty:
					if k == w-1 {
						topEmpty = true
					}
				}
			}
		}
		if topEmpty {
			s.shrink(w)
		}
		if !busy {
			return nil, 0, false
		}
		// The holder of a lock may be preempted: let it run, or this loop can
		// keep the processor from it.
		runtime.Gosched()
	}
}

// tryTake unlinks a waiting inbox of st, from the end that oldest picks, unless
// st is empty or locked.
func (st *inboxStack[T]) tryTake(oldest bool) (*inbox[T], uint64, inboxTakeResult) {
	if st.empty.Load() {
		return nil, 0, inboxTakeEmpty
	}
	if !st.mu.TryLock() {
		return nil, 0, inboxTakeBusy
	}
	defer st.mu.Unlock()
	pick := st.waiting.Back
	if oldest {
		pick = st.waiting.Front
	}
	for ib := pick(); ib != nil; ib = pick() {
		st.unlink(ib)
		if gen, s := ib.loadState(); s == inboxWaiting {
			return ib, gen, inboxTakeDone
		}
	}
	return nil, 0, inboxTakeEmpty
}

// shrink retires the top stack while it is empty past inboxStackShrinkDelay,
// starting at width w.
func (s *inboxStacks[T]) shrink(w int) {
	now := inboxClock()
	for ; w > 1; w-- {
		st := s.stack(w - 1)
		if !st.empty.Load() || !st.mu.TryLock() {
			return
		}
		retired := st.waiting.Back() == nil &&
			now-st.emptiedAt.Load() > int64(inboxStackShrinkDelay) &&
			s.width.CompareAndSwap(int64(w), int64(w-1))
		st.mu.Unlock()
		if !retired {
			return
		}
	}
}

// remove unlinks ib from the stack it was pushed onto if it is still linked,
// and reports whether it was: false means a sender unlinked it first.
func (s *inboxStacks[T]) remove(ib *inbox[T]) bool {
	st := ib.stack
	st.mu.Lock()
	defer st.mu.Unlock()
	if !ib.Linked() {
		return false
	}
	st.unlink(ib)
	return true
}

// unlink removes ib under st.mu.
func (st *inboxStack[T]) unlink(ib *inbox[T]) {
	st.waiting.Remove(ib)
	if st.waiting.Back() == nil {
		st.empty.Store(true)
		if st.index > 0 {
			st.emptiedAt.Store(inboxClock())
		}
	}
}

// isEmpty reports whether every stack read empty: a lock-free snapshot.
func (s *inboxStacks[T]) isEmpty() bool {
	w := int(s.width.Load())
	for i := range w {
		if !s.stack(i).empty.Load() {
			return false
		}
	}
	return true
}

// inboxStackTrait gives LIFO receiver selection: within a stack, the most
// recently registered ("hot") receiver gets the next item, enabling natural
// worker scaling through timeout.
type inboxStackTrait[T any] struct{}

func (inboxStackTrait[T]) Init(s *inboxStacks[T])                      { s.init() }
func (inboxStackTrait[T]) Push(s *inboxStacks[T], ib *inbox[T])        { s.push(ib) }
func (inboxStackTrait[T]) Remove(s *inboxStacks[T], ib *inbox[T]) bool { return s.remove(ib) }
func (inboxStackTrait[T]) Empty(s *inboxStacks[T]) bool                { return s.isEmpty() }

func (inboxStackTrait[T]) TryPop(s *inboxStacks[T]) (*inbox[T], uint64, bool) {
	return s.take(false)
}

// inboxShardedQueueTrait gives FIFO receiver selection within a stack: among the
// receivers of one stack the longest-waiting gets the next item. Between stacks
// there is no order.
type inboxShardedQueueTrait[T any] struct{}

func (inboxShardedQueueTrait[T]) Init(s *inboxStacks[T])                      { s.init() }
func (inboxShardedQueueTrait[T]) Push(s *inboxStacks[T], ib *inbox[T])        { s.push(ib) }
func (inboxShardedQueueTrait[T]) Remove(s *inboxStacks[T], ib *inbox[T]) bool { return s.remove(ib) }
func (inboxShardedQueueTrait[T]) Empty(s *inboxStacks[T]) bool                { return s.isEmpty() }

func (inboxShardedQueueTrait[T]) TryPop(s *inboxStacks[T]) (*inbox[T], uint64, bool) {
	return s.take(true)
}
