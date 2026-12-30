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
// parties that would add to them while more than one waits. When the backlog
// clears, one waiting party is woken and given the turn: it passes, whatever the
// count is by then, and ends its turn (endTurn), which gives the turn to the
// next while the backlog stays unsaturated. The turn goes to the body that has
// waited longest, or work of a handler that rests here, and only without any of
// them to the top-level submit that has waited longest: work that the pool has
// already started goes before new work (PN 2026-12-25). A party that arrives
// unsaturated passes at once, also while a woken party is on its way: it uses
// the gap that the wake leaves. It cannot take the turn, but it uses capacity,
// so the waiters behind move up more slowly.
//
// While a waiter may pass (next), someone has the turn or is about to give it.
// Every transition keeps that: leave, unpark and endTurn change the state first
// and then look for a waiter (open), and a waiter registers first and then looks
// at the state (saturated for a body, holdsIntake for a top-level submit).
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

	// instances is set for a Regulator's instanceWaiting.
	instances bool

	count  atomic.Int32
	parked atomic.Int32 // bodies that wait here (park)
	turn   atomic.Bool
	bodies rdvq.Waiters[permits.Wake] // bodies, and resting work of handlers
	intake rdvq.Waiters[permits.Wake] // top-level submits
}

func (b *backlog) init(pool *poolScope) {
	b.pool = pool
	b.bodies.Init()
	b.intake.Init()
}

// resetWaiters is part of the recycling of what the backlog is in.
func (b *backlog) resetWaiters() {
	b.bodies.Reset()
	b.intake.Reset()
}

// saturated reports whether more than one unit waits: one keeps the
// bottleneck busy, a second is backlog.
func (b *backlog) saturated() bool { return b.count.Load() > 1 }

// holdsIntake reports whether a top-level submit waits here: while the backlog
// is saturated, and also while bodies are parked at it. At its pool's skim
// backlog that holds also right after the submit has pumped the queue empty: the
// values still counted are about to need a pump, and a submit that goes on takes
// one away (PN 2026-12-25). A parked body has given
// its permits back, so a submit that passed it could admit another body to park
// behind it, without end. A body passes whenever the backlog is unsaturated:
// it is in the pool already.
func (b *backlog) holdsIntake() bool { return b.saturated() || b.parked.Load() > 0 }

// park counts a body that is about to wait here, until unpark.
func (b *backlog) park() { b.parked.Add(1) }

// unpark ends a body's wait. If the body has the turn, its endTurn follows and
// looks for the next waiter; if not, a top-level submit may have registered
// because of this body alone, so unpark looks for it.
func (b *backlog) unpark(turn bool) {
	b.parked.Add(-1)
	if !turn {
		b.open()
	}
}

// shouldWait implements blockPoint: the party that blocks and helps is a
// top-level submit.
func (b *backlog) shouldWait() bool { return b.holdsIntake() }

// WaitFunc implements blockPoint, for a top-level submit.
func (b *backlog) WaitFunc(confirmFn func() bool, selectFn rdvq.WaitSelectFunc[permits.Wake]) (permits.Wake, bool) {
	return b.intake.WaitFunc(confirmFn, selectFn)
}

// busy reports whether the backlog is saturated, a party that waited at it
// has the turn, or a body is parked at it.
func (b *backlog) busy() bool { return b.turn.Load() || b.saturated() || b.parked.Load() > 0 }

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

// next returns the list whose longest waiter may have the turn now, or nil.
func (b *backlog) next() *rdvq.Waiters[permits.Wake] {
	switch {
	case !b.saturated() && !b.bodies.Empty():
		return &b.bodies
	case !b.holdsIntake() && !b.intake.Empty():
		return &b.intake
	}
	return nil
}

// open gives the turn to the next waiter, if there is one and nobody has the
// turn. Whatever can let a waiter pass calls open after it: leave, unpark and
// endTurn.
func (b *backlog) open() {
	for b.next() != nil && b.turn.CompareAndSwap(false, true) {
		if w := b.next(); w != nil && w.Notify(permits.Wake{}) {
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
