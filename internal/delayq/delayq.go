// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

// Package delayq implements a deadline-ordered queue for deadline-driven work
// that no goroutine owns. [Queue.Reschedule] sets the time at which an item
// becomes ready, [Queue.Drain] returns the items that are ready plus the next
// pending time, and a wake hook reports a time that is earlier than every
// other in the queue.
//
// The time is the "at" parameter of Reschedule. The queue owns it and stores it
// as the item's deadline: the time by which the queue must release the item to
// honor the request. The item type T need not expose a time of its own, so item
// state visible to user code cannot drift out of sync with the ordering the
// queue uses; the item is required only to track its heap position via the
// [Item] interface, which user code should treat as opaque queue bookkeeping.
//
// Typical use:
//
//	var q delayq.Queue[*myItem]
//	q.Init(armTimer) // armTimer reads q.NextDeadline
//
//	// Producer side
//	q.Reschedule(item, at)
//
//	// When the timer fires
//	ready, next := q.Drain(time.Now(), ready[:0])
//	for _, it := range ready { ... }
//	// Arm the timer for next (zero Time means the queue is empty).
package delayq

import (
	"sync"
	"time"

	"github.com/petenewcomb/streampool/internal/heap"
)

// Item is the contract for an entry stored in a [Queue]. An item exposes
// a pointer to its [ScheduledState] — the queue's per-item bookkeeping —
// and never touches that state's fields itself. Routing all position
// access through the queue (which mutates it only under q.mu) means the
// item type structurally cannot take its own lock during a heap
// operation, which is what keeps the queue's mutex from waiting on
// caller-held locks. See [ScheduledState].
type Item interface {
	ScheduledState() *ScheduledState
}

// ScheduledState is the per-item bookkeeping a [Queue] keeps for an entry.
// An [Item] embeds one (typically via an embeddable helper) and surfaces
// a pointer to it through [Item.ScheduledState]; only the queue reads or
// writes its fields, and only under q.mu.
//
// position is a tri-state, read by [Queue.Expedite], [Queue.Reschedule],
// and [Queue.ClaimForFlush] to tell an item's history apart:
//   - zero: never scheduled;
//   - positive: currently queued (1-based heap index);
//   - negative: drained, removed or claimed.
type ScheduledState struct {
	position int
}

// Position reports the item's tri-state position (see [ScheduledState]).
// It is a read-only query for callers that want to inspect an item's
// queue history; the queue itself mutates the position only under q.mu.
func (s *ScheduledState) Position() int { return s.position }

// entry is the by-value heap record pairing an item with its queue-
// managed deadline. Stored directly in the underlying heap slice; no
// per-entry pointer allocations. Less, Position, and SetPosition
// delegate the heap-position tracking to the embedded item — see the
// [Item] interface contract.
type entry[T Item] struct {
	item     T
	deadline time.Time
}

func (e entry[T]) Less(other entry[T]) bool { return e.deadline.Before(other.deadline) }
func (e entry[T]) Position() int            { return e.item.ScheduledState().position }
func (e entry[T]) SetPosition(p int)        { e.item.ScheduledState().position = p }

// Queue is a deadline-ordered queue of T values. The zero value is not
// usable; call [Queue.Init] before use.
type Queue[T Item] struct {
	mu sync.Mutex
	h  heap.Heap[entry[T]]

	// wake is invoked by Reschedule, outside mu, when it makes the earliest
	// deadline earlier. It is the caller's hook for arming a timer. Nil
	// disables the call.
	wake func()
}

// Init prepares q for use. wake is invoked from [Queue.Reschedule] whenever the
// new deadline is earlier than every other in the queue; pass nil if no such
// notification is needed.
func (q *Queue[T]) Init(wake func()) {
	q.wake = wake
}

// Drain returns all items whose deadline is at or before now,
// appended to the caller-supplied ready slice for the typical
// reuse-the-slice idiom, along with the earliest remaining deadline
// (the zero Time when the queue is empty). Drained items are no
// longer in the queue. Safe for concurrent callers; one Drain at a time runs.
func (q *Queue[T]) Drain(now time.Time, ready []T) (drained []T, next time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()

	for q.h.Len() > 0 && !q.h.Peek().deadline.After(now) {
		ready = append(ready, q.h.Pop().item)
	}
	return ready, q.next()
}

// Expedite removes item from the queue and returns it so the caller can
// process it immediately, regardless of its deadline. Safe for concurrent
// callers; one heap mutation runs at a time.
//
// The outcome turns on item's tri-state position (see [Item]):
//   - currently queued: removed and returned as (item, true);
//   - previously queued, already drained or removed: a benign no-op,
//     returned as (zero, false) — the item is already on its way out;
//   - never scheduled: a programming error, so Expedite panics.
//
// On return a found item is no longer in the heap, so the caller may hand it
// onward without risk of a later Drain also returning it.
func (q *Queue[T]) Expedite(item T) (T, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()

	p := item.ScheduledState().position
	if p == 0 {
		panic("delayq: Expedite of a never-scheduled item")
	}

	found := q.h.Remove(entry[T]{item: item})

	if !found {
		// p < 0: previously queued, already drained or removed.
		return *new(T), false
	}
	return item, true
}

// Reschedule ensures item is queued to become due at at, returning whether it
// did so. The caller learns, atomically with the heap state, whether the item
// is still schedulable:
//   - if item was already drained or removed (negative position), a flush
//     for it is already in flight elsewhere, so Reschedule is a no-op and
//     returns false;
//   - otherwise item is inserted afresh (zero position) or updated in
//     place (positive position) to become due at at, and returns true.
//
// at must be non-zero: the zero Time says that the queue is empty (see
// [Queue.NextDeadline]), so it panics. A caller wanting "ready now" passes
// time.Now().
//
// Callers hold their own per-item lock across the schedulable decision, so
// the only resulting lock order is caller-lock → q.mu. Safe for
// concurrent callers; one heap mutation runs at a time.
func (q *Queue[T]) Reschedule(item T, at time.Time) bool {
	if at.IsZero() {
		panic("delayq: Reschedule with zero time")
	}
	rescheduled, lowered := q.reschedule(item, at)
	// Outside q.mu: the hook may read NextDeadline.
	if lowered && q.wake != nil {
		q.wake()
	}
	return rescheduled
}

func (q *Queue[T]) reschedule(item T, at time.Time) (rescheduled, lowered bool) {
	q.mu.Lock()
	defer q.mu.Unlock()

	if item.ScheduledState().position < 0 {
		return false, false
	}
	old := q.next()
	q.h.Push(entry[T]{item: item, deadline: at})
	return true, old.IsZero() || at.Before(old)
}

// ClaimForFlush atomically arbitrates whether the caller may flush item
// out-of-band, returning true if so:
//   - if item was already drained or removed (negative position), a flush
//     is already in flight elsewhere, so ClaimForFlush returns false and
//     the caller must not flush it;
//   - otherwise it removes item from the heap, if it was queued, and
//     returns true, granting the caller the sole flush.
//
// Because a concurrent [Queue.Drain] and a ClaimForFlush serialize on
// q.mu and exactly one observes item as still-queued, at most one party
// ever flushes a given item. Lock order caller-lock → q.mu, as for
// [Queue.Reschedule]. Safe for concurrent callers.
func (q *Queue[T]) ClaimForFlush(item T) bool {
	q.mu.Lock()
	defer q.mu.Unlock()

	state := item.ScheduledState()
	if state.position < 0 {
		return false
	}

	q.h.Remove(entry[T]{item: item})
	state.position = -1
	return true
}

// Unschedule removes item from the queue and makes it as if never scheduled, so that
// a later Reschedule takes it again. It returns false, and changes nothing, if item
// was already drained or claimed.
func (q *Queue[T]) Unschedule(item T) bool {
	q.mu.Lock()
	defer q.mu.Unlock()

	state := item.ScheduledState()
	if state.position < 0 {
		return false
	}
	q.h.Remove(entry[T]{item: item})
	state.position = 0
	return true
}

// NextDeadline reports the earliest deadline in the queue (the zero Time when the
// queue is empty). A caller that arms a timer for it should read it here under the
// caller's own arm lock, and not use a value from an earlier call: the last arm then
// always reflects the true earliest.
func (q *Queue[T]) NextDeadline() time.Time {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.next()
}

// next is NextDeadline for a caller that holds q.mu.
func (q *Queue[T]) next() time.Time {
	if q.h.Len() == 0 {
		return time.Time{}
	}
	return q.h.Peek().deadline
}
