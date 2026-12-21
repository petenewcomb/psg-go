// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"sync/atomic"

	"github.com/petenewcomb/streampool/internal/pacer"
	"github.com/petenewcomb/streampool/internal/permits"
	"github.com/petenewcomb/streampool/internal/rdvq"
)

// backlog counts the units that wait at a bottleneck, and holds back the
// parties that would add to them while more than one waits. The parties
// wait in arrival order. When the backlog clears, the one that has waited
// longest is woken and given the turn: it passes, whatever the count is by
// then, and ends its turn (endTurn), which gives the turn to the next while
// the backlog stays unsaturated. A party that arrives unsaturated passes at
// once, also while a woken party is on its way: it uses the gap that the
// wake leaves. It cannot take the turn, but it uses capacity, so the waiters
// behind move up more slowly.
//
// While the backlog is unsaturated and parties wait, someone has the turn or
// is about to give it. Every transition keeps that: leave and endTurn change
// the state first and then look for a waiter (open), and a waiter registers
// first and then looks at the state (saturated).
//
// A party that has the turn must end it before it waits for anything or runs
// user code: while it has the turn, no waiter can get one. The one wait with
// the turn is endTurn's own, for the pacer.
//
// A backlog is a grounding where it holds back a domain's intake: a
// [Regulator]'s ops waiting for a permit, or a pool's skim values.
type backlog struct {
	// pool is set for a pool's skim values: only that pool's parties wait at
	// the backlog, and it lives as long as the scope.
	pool *poolScope

	count   atomic.Int32
	turn    atomic.Bool
	waiters rdvq.Waiters[permits.Wake]
}

func (b *backlog) init(pool *poolScope) {
	b.pool = pool
	b.waiters.Init()
}

// saturated reports whether more than one unit waits: one keeps the
// bottleneck busy, a second is backlog.
func (b *backlog) saturated() bool { return b.count.Load() > 1 }

// shouldWait implements blockPoint.
func (b *backlog) shouldWait() bool { return b.saturated() }

// WaitFunc implements blockPoint.
func (b *backlog) WaitFunc(confirmFn func() bool, selectFn rdvq.WaitSelectFunc[permits.Wake]) (permits.Wake, bool) {
	return b.waiters.WaitFunc(confirmFn, selectFn)
}

// busy reports whether the backlog is saturated or a party that waited at it
// has the turn.
func (b *backlog) busy() bool { return b.turn.Load() || b.saturated() }

// enter counts a unit that waits.
func (b *backlog) enter() { b.count.Add(1) }

// leave takes a unit out of the count. The decrement to one ends the
// saturation.
func (b *backlog) leave() {
	switch n := b.count.Add(-1); {
	case n < 0:
		panic("streampool: backlog count decremented below zero")
	case n == 1:
		b.open()
	}
}

// open gives the turn to the party that has waited longest, if the backlog
// is unsaturated and nobody has the turn.
func (b *backlog) open() {
	for !b.saturated() && !b.waiters.Empty() && b.turn.CompareAndSwap(false, true) {
		if b.waiters.Notify(permits.Wake{}) {
			return
		}
		b.turn.Store(false) // the waiter withdrew; another may have registered
	}
}

// endTurn ends the caller's turn. The caller first waits for the pacer: the
// notification that follows makes the next waiter, a producer, runnable.
func (b *backlog) endTurn() {
	pacer.WaitToNotify()
	b.turn.Store(false)
	b.open()
}
