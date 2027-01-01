// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/petenewcomb/streampool/internal/omnipool"
	"github.com/petenewcomb/streampool/internal/pacer"
	"github.com/petenewcomb/streampool/internal/permits"
	"github.com/petenewcomb/streampool/internal/rdvq"
	"github.com/petenewcomb/streampool/internal/timerp"
)

// entry holds back the calls of [Run] made at one level, that is in one scope, or outside
// any (rootEntry): new work waits while older work waits inside. The scopes opened here are
// siblings. What waits in one of them, at any depth, came in before a call that arrives
// now, and is never further up that caller's own goroutine, so a call does not wait
// for itself (docs/plan/entry-gate.md).
//
// A call waits only for the bottlenecks that scopes from the same place have waited at:
// those that the call's [Regulator] has learned. The calls of one Regulator stand in one
// line, in order of arrival.
type entry struct {
	// waiting is the sum of the counts in at, and queued counts the calls in lines. Both
	// are read without mu by a call that may not have to wait.
	waiting atomic.Int32
	queued  atomic.Int32

	mu    sync.Mutex
	at    []entryWait  // where submits inside wait
	lines []*entryLine // those with calls in them
}

var rootEntry entry

// entryWait counts the waiters inside at one bottleneck.
type entryWait struct {
	at *backlog
	n  int
}

// entryLine is the line of the calls of one Regulator at one entry. Its fields are
// guarded by the entry's mu.
type entryLine struct {
	reg *Regulator
	// needed marks the line of the calls that an accumulate, a flush or a handler waits for
	// (ctxMeta.needed). They do not wait for what waits for a funnel's instance, since the
	// caller may have that.
	needed bool
	// calls counts those in waiters, and those that are woken and not yet running.
	calls int
	// turn is set from the wake of a call, because the line is open, until it runs and wakes
	// the next.
	turn bool
	// left counts the returns with the line closed.
	left    uint
	waiters rdvq.Waiters[entryWake]
}

// entryWake lets a call in. turn says that it has the line's turn.
type entryWake struct{ turn bool }

// Forward implements [rdvq.Notification].
func (entryWake) Forward() {}

var entryLinePool = omnipool.For[entryLine]()

// Init implements [omnipool.Initer].
func (l *entryLine) Init() { l.waiters.Init() }

// Reset implements [omnipool.Resetter].
func (l *entryLine) Reset() {
	l.waiters.Reset()
	l.reg, l.needed, l.turn, l.left = nil, false, false, 0
}

// showWait counts a submit that waits at b in the scope rs as waiting inside rs and every
// scope around it, until hideWait. Every [Run] around it learns b. A scope's skim backlog is not
// counted: only the scope's own parties wait there.
func (rs *runScope) showWait(b *backlog) {
	if b.scope != nil {
		return
	}
	for s := rs; s != nil; s = s.up {
		s.reg.learn(b)
		s.entry.add(b)
	}
}

func (rs *runScope) hideWait(b *backlog) {
	if b.scope != nil {
		return
	}
	for s := rs; s != nil; s = s.up {
		s.entry.remove(b)
	}
}

func (e *entry) add(b *backlog) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.waiting.Add(1)
	for i := range e.at {
		if e.at[i].at == b {
			e.at[i].n++
			return
		}
	}
	e.at = append(e.at, entryWait{at: b, n: 1})
}

func (e *entry) remove(b *backlog) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.waiting.Add(-1)
	for i := range e.at {
		if e.at[i].at != b {
			continue
		}
		e.at[i].n--
		if e.at[i].n == 0 {
			last := len(e.at) - 1
			e.at[i], e.at[last] = e.at[last], entryWait{}
			e.at = e.at[:last]
			for _, l := range e.lines {
				e.open(l)
			}
		}
		return
	}
	panic("streampool: a wait ended that the entry did not count")
}

// closed returns a bottleneck that calls of reg have to wait for, or nil. Called with mu.
func (e *entry) closed(reg *Regulator, needed bool) *backlog {
	if len(e.at) == 0 {
		return nil
	}
	return reg.find(func(b *backlog) bool {
		if needed && b.instances {
			return false
		}
		for i := range e.at {
			if e.at[i].at == b {
				return true
			}
		}
		return false
	})
}

// open wakes the first call of l if l is open and no call has the turn. Called with mu.
func (e *entry) open(l *entryLine) {
	if !l.turn && !l.waiters.Empty() && e.closed(l.reg, l.needed) == nil {
		l.turn = l.waiters.Notify(entryWake{turn: true})
	}
}

// line returns the line of reg, or nil if no call is in it. Called with mu.
func (e *entry) line(reg *Regulator, needed bool) *entryLine {
	for _, l := range e.lines {
		if l.reg == reg && l.needed == needed {
			return l
		}
	}
	return nil
}

// join puts the caller in the line of reg, or returns nil if it does not have to wait. A body that
// has to teaches the bottleneck to its own domain, own, so that the submits that start such
// bodies are held back.
func (e *entry) join(own, reg *Regulator, needed bool) *entryLine {
	if reg.groundings.Empty() || e.waiting.Load() == 0 && e.queued.Load() == 0 {
		return nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	b := e.closed(reg, needed)
	if b != nil {
		own.learn(b)
	}
	l := e.line(reg, needed)
	if l == nil {
		if b == nil {
			reg.pruneStale()
			return nil
		}
		l = entryLinePool.Get()
		l.reg, l.needed = reg, needed
		e.lines = append(e.lines, l)
	}
	l.calls++
	e.queued.Add(1)
	return l
}

// wait waits in l, which the caller has joined, and leaves it. It returns false if done or
// timeout ended the wait.
func (e *entry) wait(l *entryLine, done <-chan struct{}, timeout <-chan time.Time) bool {
	wake, woken := l.waiters.WaitFunc(func() bool {
		e.mu.Lock()
		defer e.mu.Unlock()
		e.open(l) // wakes the longest waiter, which may be this one
		return true
	}, func(ch <-chan entryWake) (entryWake, bool) {
		select {
		case n := <-ch:
			return n, true
		case <-done:
		case <-timeout:
		}
		return entryWake{}, false
	})
	if woken {
		pacer.WaitToNotify()
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if wake.turn {
		l.turn = false
	}
	e.open(l)
	e.queued.Add(-1)
	l.calls--
	if l.calls == 0 {
		e.drop(l)
	}
	return woken
}

func (e *entry) drop(l *entryLine) {
	for i := range e.lines {
		if e.lines[i] == l {
			last := len(e.lines) - 1
			e.lines[i], e.lines[last] = e.lines[last], nil
			e.lines = e.lines[:last]
			break
		}
	}
	entryLinePool.Release(l)
}

// returned lets in the next call of the line of a call that returns: one out, one in. If
// the line is closed it does so only every second time, so that less and less is inside.
func (e *entry) returned(reg *Regulator, needed bool) {
	if e.queued.Load() == 0 {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	l := e.line(reg, needed)
	if l == nil || l.waiters.Empty() {
		return
	}
	if e.closed(reg, needed) != nil {
		l.left++
		if l.left%2 == 0 {
			return
		}
	}
	l.waiters.Notify(entryWake{})
}

// enter waits until a call of [Run] with ctx and reg may open a scope at e. Its error is
// errExpired, or the cause of ctx's cancellation. own is the caller's domain, or nil. The
// caller's permits are lent through bracket meanwhile.
func (e *entry) enter(
	ctx context.Context, own, reg *Regulator, needed bool, bracket *lazyPark, deadline time.Time,
) error {
	if pacer.HoldsNewWork() {
		if err := waitToEnter(ctx, bracket, deadline, pacer.WaitNewWork); err != nil {
			return err
		}
	}
	if l := e.join(own, reg, needed); l != nil {
		err := waitToEnter(ctx, bracket, deadline,
			func(done <-chan struct{}, timeout <-chan time.Time) bool { return e.wait(l, done, timeout) })
		if err != nil {
			pacer.NewWorkDone() // it passed the netpoll gate
		}
		return err
	}
	return nil
}

func waitToEnter(
	ctx context.Context, bracket *lazyPark, deadline time.Time,
	wait func(done <-chan struct{}, timeout <-chan time.Time) bool,
) error {
	bracket.Secure()
	timer := deadlineTimer(deadline)
	defer timerp.Put(timer)
	if wait(waitDone(ctx), timerCh(timer)) {
		return nil
	}
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	return errExpired
}

// insert adds a hold for pool to the admission h, which may be nil, in the order of
// acquisition, and returns its head. If there is one for pool, it gets the larger weight.
func (h *heldPermit) insert(pool *permits.Pool, weight int) *heldPermit {
	at := &h
	for *at != nil && (*at).pool.Rank() < pool.Rank() {
		at = &(*at).next
	}
	if *at != nil && (*at).pool == pool {
		(*at).weight = max((*at).weight, weight)
		return h
	}
	n := heldPermitPool.Get()
	n.pool, n.weight, n.next = pool, weight, *at
	*at = n
	return h
}

// within returns the admission for a call with the limiters of h, whose caller has the
// permits of outer: none if outer covers it, else one for the limiters of both. It may free h.
func (h *heldPermit) within(outer *heldPermit) *heldPermit {
	if outer.covers(h) {
		h.free()
		return nil
	}
	for o := outer; o != nil; o = o.next {
		h = h.insert(o.pool, o.weight)
	}
	return h
}

// covers reports whether the admission h has the permits of o. h may be nil.
func (h *heldPermit) covers(o *heldPermit) bool {
	for ; o != nil; o = o.next {
		m := h
		for m != nil && m.pool != o.pool {
			m = m.next
		}
		if m == nil || m.weight < o.weight {
			return false
		}
	}
	return true
}

// admit takes the permits of h for a scope, whose meta h is anchored to and whose ctx this
// is. It waits as a body waits for a permit of a task that it submits.
func (h *heldPermit) admit(ctx context.Context, bracket *lazyPark, deadline time.Time) error {
	for r := h; r != nil; r = r.next {
		if r.acquire(h) {
			continue
		}
		if err := r.gateErr(); err != nil {
			return err
		}
		if expired(deadline) {
			return errExpired
		}
		if err := bodyParkAcquire(ctx, r, h, bracket, deadline); err != nil {
			return err
		}
	}
	if h.claim(ctx) {
		return nil
	}
	for r := h; r != nil; r = r.next {
		if err := r.gateErr(); err != nil {
			return err
		}
	}
	return context.Cause(ctx)
}
