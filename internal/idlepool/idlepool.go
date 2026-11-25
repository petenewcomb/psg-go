// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

// Package idlepool keeps the idle members of a set of live objects so that a
// new member is made only when the existing ones are in use. The caller owns
// the members: it makes one when [Pool.Take] misses, gives it back with
// [Pool.Release], and ends its life with [Pool.Remove]. A member is idle while
// it is in the pool and held while it is out of it.
//
// The pool is an array of stacks, each one mutex and one LIFO list. A
// goroutine uses the stack that a process-wide token pool assigns to its
// processor. Each stack keeps one idle member as its reserve, which other
// stacks may not steal. A Take that finds its own stack empty steals from a
// stack that holds two or more, and misses if it finds none. A count of the
// stacks that hold two or more lets a Take miss at once when there are none.
//
// [Pool.Take] misses when its own stack is empty and one pass over the other
// stacks finds none that holds two or more members. The pass reads the stacks
// one at a time, so a member released onto a stack it has already read is not
// seen. The number of live members is therefore about the peak number of
// goroutines between the start of a Take and the end of the matching Release,
// plus the number of stacks less one, and can exceed it. With one stack, the
// pass has no stacks to read, and the pool makes a member only when every
// member is held.
//
// The pool starts as one stack. A processor that finds its own stack's lock
// held tries the next stack at once, and the first stack whose lock it gets
// becomes its own. When the failed tries in the pool since the last growth add
// up to the number of stacks, the array doubles, up to GOMAXPROCS rounded up to
// a power of two. The design record is WORKING_NOTES.md, "THE INSTANCE STACK".
package idlepool

import (
	"math/bits"
	"math/rand/v2"
	"sync"
	"sync/atomic"

	"github.com/petenewcomb/streampool/internal/dll"
	"github.com/petenewcomb/streampool/internal/gomaxprocs"
)

// Item is the constraint for members of a [Pool]. Embedding [Links] satisfies
// it.
type Item[T any] interface {
	dll.Item[T]
	// IdleLinks returns the member's embedded Links. It exists for the pool's
	// own use.
	IdleLinks() *Links[T]
}

// Links makes a type a member of a [Pool]. Embed it; its zero value is ready to
// use. A member may be in at most one pool at a time.
type Links[T any] struct {
	dll.Links[T]
	// home is one more than the index of the stack the member is in, or 0
	// while it is held. It is written under that stack's lock and read without
	// it by Remove.
	home atomic.Uint32
}

// IdleLinks implements [Item] on behalf of types that embed Links.
func (l *Links[T]) IdleLinks() *Links[T] {
	return l
}

// Pool is a set of idle members. The zero value is an empty pool of one stack,
// ready to use.
type Pool[T Item[T]] struct {
	first  stack[T]
	stacks atomic.Pointer[stackArray[T]] // nil while the pool is only first
	// grownAt is the value of probes at the pool's last growth.
	grownAt atomic.Uint64
	fixed   bool // never grow
	_       [64 - 8 - 8 - 1]byte
	// spares is the number of stacks that hold two or more members. A stack
	// changes it under its own lock, when its stateSpare bit changes.
	spares atomic.Int32
	_      [64 - 4]byte
	// probes is the number of stacks tried after a held lock, over the pool's
	// life.
	probes atomic.Uint64
	_      [64 - 8]byte
	stats  Stats
}

// State bits of a stack.
const (
	stateNonEmpty = 1 << iota // the stack holds a member
	stateSpare                // the stack holds two or more members
)

// stack is one mutex-guarded LIFO stack of idle members, alone on its cache
// line.
type stack[T Item[T]] struct {
	mu sync.Mutex
	// state holds stateNonEmpty and stateSpare. It is written only under mu
	// and read without it.
	state atomic.Uint32
	list  dll.List[T]
	_     [32]byte
}

// stackArray is the pool's stacks once it has grown. Element 0 is the pool's
// first stack. A growth copies the elements into a larger array, so a stack
// keeps its index for the pool's whole life.
type stackArray[T Item[T]] struct {
	stacks []*stack[T]
	mask   uint32
}

// token assigns a processor its stack: the stack's index is n masked to the
// width of the array. Tokens live in one process-wide sync.Pool, so a processor
// usually gets back the token it put; when the garbage collector drops tokens,
// processors get new random ones, which costs only affinity.
type token struct {
	n uint32
}

var tokens = sync.Pool{New: func() any { return &token{n: rand.Uint32()} }} //nolint:gosec // spreading, not secrecy

// Stats counts the events of a pool's slow paths. The fast paths count
// nothing.
type Stats struct {
	Misses       atomic.Int64 // Take calls that found no member
	Steals       atomic.Int64 // members taken from another stack's spares
	Collects     atomic.Int64 // passes over the other stacks
	StacksRead   atomic.Int64 // stack states read during passes
	Moves        atomic.Int64 // stacks tried after a held lock
	Growths      atomic.Int64
	FailedRemove atomic.Int64 // Remove calls that found the member held
}

// Stats returns the pool's counters.
func (p *Pool[T]) Stats() *Stats {
	p.stats.Moves.Store(int64(p.probes.Load())) //nolint:gosec // G115: a count of events
	return &p.stats
}

// Take returns an idle member and true, or the zero value and false. False
// means that the caller's own stack was empty and a pass over the other stacks
// found no spare member, so the caller may make a new member. The member
// returned is held by the caller.
func (p *Pool[T]) Take() (T, bool) {
	tok := tokens.Get().(*token)
	defer tokens.Put(tok)
	if arr := p.stacks.Load(); arr != nil {
		if i := tok.n & arr.mask; arr.stacks[i].state.Load()&stateNonEmpty == 0 {
			return p.steal(arr, i)
		}
	}
	s, i, arr := p.lockOwn(tok)
	var zero T
	if s.list.Front() != zero {
		item := p.popLocked(s)
		s.mu.Unlock()
		return item, true
	}
	s.mu.Unlock()
	if arr == nil {
		// The first stack was empty under its lock. While the array is still
		// absent, no other stack exists, so that was a moment when the pool held
		// no members.
		if arr = p.stacks.Load(); arr == nil {
			p.stats.Misses.Add(1)
			return zero, false
		}
	}
	return p.steal(arr, i)
}

// steal makes one pass over the stacks of arr other than own, and takes a
// spare from the first that has one. It reports a miss if none has, and
// without the pass if no stack holds a spare.
func (p *Pool[T]) steal(arr *stackArray[T], own uint32) (T, bool) {
	var zero T
	if p.spares.Load() == 0 {
		p.stats.Misses.Add(1)
		return zero, false
	}
	p.stats.Collects.Add(1)
	stacks := arr.stacks
	n := uint32(len(stacks)) //nolint:gosec // G115: the array never exceeds GOMAXPROCS rounded up
	p.stats.StacksRead.Add(int64(n - 1))
	for k := uint32(1); k < n; k++ {
		s := stacks[(own+k)%n]
		if s.state.Load()&stateSpare == 0 {
			continue
		}
		s.mu.Lock()
		if s.state.Load()&stateSpare != 0 {
			item := p.popLocked(s)
			s.mu.Unlock()
			p.stats.Steals.Add(1)
			return item, true
		}
		s.mu.Unlock()
	}
	p.stats.Misses.Add(1)
	return zero, false
}

// Release gives back a held member. It goes onto the stack of the caller's
// processor.
func (p *Pool[T]) Release(item T) {
	tok := tokens.Get().(*token)
	defer tokens.Put(tok)
	s, i, _ := p.lockOwn(tok)
	s.list.PushFront(item)
	item.IdleLinks().home.Store(i + 1)
	p.setState(s)
	s.mu.Unlock()
}

// Remove takes member item out of the pool for good, and reports whether it
// was idle. False means the member is held.
func (p *Pool[T]) Remove(item T) bool {
	links := item.IdleLinks()
	for {
		home := links.home.Load()
		if home == 0 {
			p.stats.FailedRemove.Add(1)
			return false
		}
		s := &p.first
		if home > 1 {
			// A member is pushed only onto a stack of the array the pusher
			// loaded, and arrays only grow, so the current array has its stack.
			s = p.stacks.Load().stacks[home-1]
		}
		s.mu.Lock()
		if links.home.Load() == home {
			s.list.Remove(item)
			links.home.Store(0)
			p.setState(s)
			s.mu.Unlock()
			return true
		}
		s.mu.Unlock()
	}
}

// popLocked takes the newest member of stack s, which must not be empty. Call
// it under s.mu.
func (p *Pool[T]) popLocked(s *stack[T]) T {
	item := s.list.Front()
	s.list.Remove(item)
	item.IdleLinks().home.Store(0)
	p.setState(s)
	return item
}

// setState makes the state bits of s match its list, and keeps the pool's
// count of spare-holding stacks in step with the stateSpare bit. Call it under
// s.mu after a change to the list.
func (p *Pool[T]) setState(s *stack[T]) {
	var zero T
	var now uint32
	if front := s.list.Front(); front != zero {
		now = stateNonEmpty
		if s.list.Next(front) != zero {
			now |= stateSpare
		}
	}
	old := s.state.Load()
	if old == now {
		return
	}
	switch {
	case old&stateSpare == 0 && now&stateSpare != 0:
		p.spares.Add(1)
	case old&stateSpare != 0 && now&stateSpare == 0:
		p.spares.Add(-1)
	}
	s.state.Store(now)
}

// lockOwn locks the caller's own stack and returns it, with its index and the
// array it is in (nil while the pool is only its first stack). If the lock of
// the token's stack is held, it tries the next stack at once, and so on; the
// first stack whose lock it gets becomes the token's. When the pool's probes
// since its last growth reach the width of the array, it grows the array and
// goes on into the new stacks. A call that tries every stack without growing
// waits for the lock of the token's stack; so does a pool that is fixed or at
// its cap.
func (p *Pool[T]) lockOwn(tok *token) (*stack[T], uint32, *stackArray[T]) {
	arr := p.stacks.Load()
	if arr == nil {
		if p.first.mu.TryLock() {
			return &p.first, 0, nil
		}
		if !p.probe(1) || !p.grow(nil) {
			p.first.mu.Lock()
			return &p.first, 0, nil
		}
		arr = p.stacks.Load()
	}
walk:
	for {
		w := uint32(len(arr.stacks)) //nolint:gosec // G115: the array never exceeds GOMAXPROCS rounded up
		for range w {
			i := tok.n & arr.mask
			if s := arr.stacks[i]; s.mu.TryLock() {
				return s, i, arr
			}
			tok.n++
			if p.probe(w) && p.grow(arr) {
				arr = p.stacks.Load()
				continue walk
			}
		}
		i := tok.n & arr.mask
		s := arr.stacks[i]
		s.mu.Lock()
		return s, i, arr
	}
}

// probe counts one stack tried after a held lock, and reports whether the
// pool's probes since its last growth have reached width w. A fixed pool
// reports false.
func (p *Pool[T]) probe(w uint32) bool {
	n := p.probes.Add(1)
	if p.fixed {
		return false
	}
	return n-p.grownAt.Load() >= uint64(w)
}

// grow doubles array old (nil while the pool is only its first stack), up to
// GOMAXPROCS rounded up to a power of two, and reports whether the pool's
// array is now wider than old, by this call or another.
func (p *Pool[T]) grow(old *stackArray[T]) bool {
	width := 1
	if old != nil {
		width = len(old.stacks)
	}
	if width >= ceilPow2(gomaxprocs.Current()) {
		return p.stacks.Load() != old
	}
	p.install(old, width<<1)
	return true
}

// install replaces array old with a new one of the given width, keeping old's
// stacks at their indexes. It does nothing if another goroutine replaced old
// first.
func (p *Pool[T]) install(old *stackArray[T], width int) {
	stacks := make([]*stack[T], width)
	stacks[0] = &p.first
	start := 1
	if old != nil {
		start = copy(stacks, old.stacks)
	}
	for i := start; i < width; i++ {
		stacks[i] = new(stack[T])
	}
	mask := uint32(width - 1) //nolint:gosec // G115: width is at most GOMAXPROCS rounded up
	arr := &stackArray[T]{stacks: stacks, mask: mask}
	if p.stacks.CompareAndSwap(old, arr) {
		p.grownAt.Store(p.probes.Load())
		p.stats.Growths.Add(1)
	}
}

func ceilPow2(n int) int {
	if n <= 1 {
		return 1
	}
	return 1 << bits.Len(uint(n-1))
}
