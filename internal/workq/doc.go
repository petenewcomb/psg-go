// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

// Package workq is the work-queue layer of the framework: one engine, the
// scheduler built on it, and the contract a work item runs under.
//
// The engine ([Accepted]) is a pump over two queues of work, fresh and
// postponed, with a waiter set for workers that find nothing to do. A pass
// retries postponed work first — unless no event since a sweep proved it
// idle could have made any of it runnable — then starts fresh work, then
// parks; a wake ends the park and the pass runs again. Work enters through
// [Accepted.Accept], for new work, or is postponed, for work already
// attempted elsewhere and waiting. The engine also carries the whole of
// notification conservation — the relay listener, held wakes, the event
// epoch, and the controller's settle rules — which
// docs/notification-conservation.md describes.
//
// The engine has two owners with disjoint needs. A wave's queue is an
// Accepted as it stands: its work is the wave's skim handling, accepted onto
// it from any goroutine and driven by whoever skims, drains, or helps the
// wave; it mints no workers and has no postpone door, so nothing but skim
// work lands on it. The [Scheduler] is the admission pool: a demand-spawned
// set of workers that admit work through a permit gate and hand each
// admitted body to an executor, never running a body themselves. It
// receives nested dispatches whose inline try missed ([Scheduler.Postpone],
// the engine's only postpone door), and it owns the only timed work in the
// system, funnel flushes with deadlines, which its timer drains into the
// engine when due.
//
// A work item runs under a driver that answers two questions when a
// resource the item needs is busy: may it register for a wake, and may it
// block ([Execution]). The engine's controller is one driver — it postpones
// and retries; [Inline] is the other, a one-shot driver for a dispatch made
// on the caller's goroutine: [Inline.Run] may block until the item starts,
// [Inline.Try] may not and reports whether it did.
//
// The design record is docs/plan/workq-split.md.
package workq
