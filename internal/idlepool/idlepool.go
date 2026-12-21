// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

// Package idlepool keeps the idle members of a set of live objects so that a
// new member is made only when the existing ones are in use. The caller owns
// the members: it makes one when [Pool.Take] misses and gives it back with
// [Pool.Release]. A member is idle while it is in the pool and held while it
// is out of it. The pool does not know when a member's life ends: a member
// whose life ends while it is idle stays in the pool, and the caller drops it
// when a Take returns it.
//
// The pool is an array of stacks. A goroutine uses the stack that a
// process-wide token pool assigns to its processor. Each stack has a mutex, a
// LIFO list and a reserve slot. A Release puts its member in its stack's slot
// if the slot is empty, with one compare-and-swap and no lock, and otherwise
// on the list under the mutex. A stack's reserve is the member in its slot or,
// while the slot is empty, the last member on its list; its other members are
// spares.
//
// A Take takes the newest member of its own stack: from the list, or from the
// slot when the list is empty. If its own stack is empty, it makes one pass
// over the other stacks that takes the first spare it finds, and then one that
// takes the first reserve it finds, and misses if neither finds a member. No
// pass waits for a lock: a stack whose lock is held is passed over, and a slot
// is taken without the lock. A count of the stacks that hold spares lets a
// Take skip the spare pass when there are none.
//
// The passes read the stacks one at a time and pass over held stacks, so a
// member on a stack that a pass has already read, or on the list of a stack
// whose lock is held, is not seen. The number of live members is therefore
// about the peak number of goroutines between the start of a Take and the end
// of the matching Release, and can exceed it. With one stack there are no
// passes, and the pool makes a member only when every member is held.
//
// The pool starts as one stack. A processor that finds its own stack's lock
// held tries the next stack at once, and the first stack whose lock it gets
// becomes its own. When the failed tries in the pool since the last growth add
// up to the number of stacks, the array doubles, up to GOMAXPROCS rounded up to
// a power of two. A processor that tries every stack without growing the array
// waits for its own stack's lock. The design record is WORKING_NOTES.md, "THE
// INSTANCE STACK".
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
	// self is the member, so that a reserve slot, which holds Links, gives the
	// member back. The Release that fills a slot writes it before the slot's
	// compare-and-swap.
	self T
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
	// spares is the number of stacks whose stateSpare bit is set. A stack
	// changes it under its own lock, when the bit changes.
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
	stateNonEmpty = 1 << iota // the list holds a member
	stateSpare                // the stack holds a spare
)

// stack is one stack of idle members, alone on its cache line.
type stack[T Item[T]] struct {
	mu sync.Mutex
	// state holds stateNonEmpty and stateSpare. It is written only under mu
	// and read without it.
	state atomic.Uint32
	list  dll.List[T]
	// slot holds the stack's reserve, or nil. A Release fills an empty slot
	// and a Take empties a full one, each with one compare-and-swap and no
	// lock.
	slot atomic.Pointer[Links[T]]
	_    [24]byte
}

// takeSlot empties s's reserve slot and returns its member, or reports false
// if the slot is empty. A failed compare-and-swap means another goroutine
// emptied or refilled the slot, so it loads again. A member found in the slot
// is idle however it got there, so taking a member that left and came back
// between the load and the swap is correct.
func (s *stack[T]) takeSlot() (T, bool) {
	for {
		l := s.slot.Load()
		if l == nil {
			var zero T
			return zero, false
		}
		if s.slot.CompareAndSwap(l, nil) {
			return l.self, true
		}
	}
}

// fillSlot puts item in s's reserve slot if the slot is empty, and reports
// whether it did.
func (s *stack[T]) fillSlot(item T) bool {
	if s.slot.Load() != nil {
		return false
	}
	l := item.IdleLinks()
	l.self = item
	return s.slot.CompareAndSwap(nil, l)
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
	Misses        atomic.Int64 // Take calls that found no member
	Steals        atomic.Int64 // spares taken from another stack
	ReserveSteals atomic.Int64 // reserves taken from another stack
	Collects      atomic.Int64 // spare passes
	StacksRead    atomic.Int64 // stack states read during spare passes
	Moves         atomic.Int64 // stacks tried after a held lock
	Growths       atomic.Int64
	OwnWaits      atomic.Int64 // waits for the own stack's lock after every stack was tried
}

// Stats returns the pool's counters.
func (p *Pool[T]) Stats() *Stats {
	p.stats.Moves.Store(int64(p.probes.Load())) //nolint:gosec // G115: a count of events
	return &p.stats
}

// Take returns an idle member and true, or the zero value and false. False
// means that the caller's own stack was empty and the passes over the other
// stacks found no member, so the caller may make a new member. The member
// returned is held by the caller.
// Idle reports whether the pool seems to hold an idle member: a stack whose
// list holds one or whose reserve slot is full. It takes no lock and reads
// each stack once, so it is a hint, stale the moment it returns: a member it
// saw may be taken first, and one released meanwhile may be missed.
func (p *Pool[T]) Idle() bool {
	idle := func(s *stack[T]) bool {
		return s.state.Load()&stateNonEmpty != 0 || s.slot.Load() != nil
	}
	arr := p.stacks.Load()
	if arr == nil {
		return idle(&p.first)
	}
	for _, s := range arr.stacks {
		if idle(s) {
			return true
		}
	}
	return false
}

func (p *Pool[T]) Take() (T, bool) {
	tok := tokens.Get().(*token)
	defer tokens.Put(tok)
	if arr := p.stacks.Load(); arr != nil {
		if i := tok.n & arr.mask; arr.stacks[i].state.Load()&stateNonEmpty == 0 {
			// The list is empty: the slot needs no lock.
			if item, ok := arr.stacks[i].takeSlot(); ok {
				return item, true
			}
			return p.steal(arr, i)
		}
	} else if p.first.state.Load()&stateNonEmpty == 0 {
		if item, ok := p.first.takeSlot(); ok {
			return item, true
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
	if item, ok := s.takeSlot(); ok {
		return item, true
	}
	if arr == nil {
		// The first stack was empty under its lock and then its slot was
		// empty. While the array is still absent, no other stack exists, so
		// that was a moment when the pool held no members.
		if arr = p.stacks.Load(); arr == nil {
			p.stats.Misses.Add(1)
			return zero, false
		}
	}
	return p.steal(arr, i)
}

// steal makes one pass over the stacks of arr other than own that takes the
// first spare it finds, and then one that takes the first reserve it finds. It
// skips the spare pass if no stack holds a spare, and reports a miss if
// neither pass finds a member. Neither pass waits for a lock.
func (p *Pool[T]) steal(arr *stackArray[T], own uint32) (T, bool) {
	stacks := arr.stacks
	n := uint32(len(stacks)) //nolint:gosec // G115: the array never exceeds GOMAXPROCS rounded up
	if p.spares.Load() != 0 {
		p.stats.Collects.Add(1)
		p.stats.StacksRead.Add(int64(n - 1))
		for k := uint32(1); k < n; k++ {
			s := stacks[(own+k)%n]
			if s.state.Load()&stateSpare == 0 || !s.mu.TryLock() {
				continue
			}
			if s.state.Load()&stateSpare != 0 {
				item := p.popLocked(s)
				s.mu.Unlock()
				p.stats.Steals.Add(1)
				return item, true
			}
			s.mu.Unlock()
		}
	}
	var zero T
	for k := uint32(1); k < n; k++ {
		s := stacks[(own+k)%n]
		if item, ok := s.takeSlot(); ok {
			p.stats.ReserveSteals.Add(1)
			return item, true
		}
		if s.state.Load()&stateNonEmpty == 0 || !s.mu.TryLock() {
			continue
		}
		if s.list.Front() != zero {
			item := p.popLocked(s)
			s.mu.Unlock()
			p.stats.ReserveSteals.Add(1)
			return item, true
		}
		s.mu.Unlock()
	}
	p.stats.Misses.Add(1)
	return zero, false
}

// Release gives back a held member. It goes onto the stack of the caller's
// processor: into its slot if the slot is empty, and otherwise onto the list
// of the stack whose lock the caller gets.
func (p *Pool[T]) Release(item T) {
	tok := tokens.Get().(*token)
	defer tokens.Put(tok)
	own := &p.first
	if arr := p.stacks.Load(); arr != nil {
		own = arr.stacks[tok.n&arr.mask]
	}
	if own.fillSlot(item) {
		return
	}
	s, _, _ := p.lockOwn(tok)
	s.list.PushFront(item)
	p.setState(s)
	s.mu.Unlock()
}

// Drain takes every member out of the pool, reserves included, and calls f
// with each one after it is out, with no lock held. A member released while
// Drain runs may be left in the pool.
func (p *Pool[T]) Drain(f func(T)) {
	stacks := []*stack[T]{&p.first}
	if arr := p.stacks.Load(); arr != nil {
		stacks = arr.stacks
	}
	var zero T
	for _, s := range stacks {
		if item, ok := s.takeSlot(); ok {
			f(item)
		}
		for {
			s.mu.Lock()
			if s.list.Front() == zero {
				s.mu.Unlock()
				break
			}
			item := p.popLocked(s)
			s.mu.Unlock()
			f(item)
		}
	}
}

// Reset makes an empty pool as new: one stack, and no counts. The caller is the
// pool's sole holder. It panics if a member is left.
func (p *Pool[T]) Reset() {
	if p.Idle() {
		panic("idlepool: Reset of a pool that holds members")
	}
	p.stacks.Store(nil)
	p.grownAt.Store(0)
	p.probes.Store(0)
	p.stats = Stats{}
}

// popLocked takes the newest member of the list of stack s, which must not be
// empty. Call it under s.mu.
func (p *Pool[T]) popLocked(s *stack[T]) T {
	item := s.list.Front()
	s.list.Remove(item)
	p.setState(s)
	return item
}

// setState sets the state bits of s, and keeps the pool's count of stacks
// that hold spares in step with the stateSpare bit. Call it under s.mu after a
// change to the list. A stack holds a spare when its list holds two or more
// members, or one while its slot is full. The slot changes without the lock,
// so stateSpare is as of the last change to the list.
func (p *Pool[T]) setState(s *stack[T]) {
	var zero T
	var now uint32
	if front := s.list.Front(); front != zero {
		now = stateNonEmpty
		if s.list.Next(front) != zero || s.slot.Load() != nil {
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
			p.stats.OwnWaits.Add(1)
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
		p.stats.OwnWaits.Add(1)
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
