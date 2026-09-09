// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

// Package workq is the work-queue layer of the framework: one engine, two
// queues built on it, and the contract a work item runs under.
//
// The engine (accepted, unexported) is a pump over two queues of work, fresh
// and postponed, with a waiter set for workers that find nothing to do. A
// pass retries postponed work first, then starts fresh work, then parks; a
// wake ends the park and the pass runs again. Work enters through two
// doors: Accept, for new work, and Postpone, for work already attempted
// elsewhere and waiting. The engine also carries the whole of notification
// conservation — the relay listener, held wakes, the event epoch, and the
// controller's settle rules — which docs/notification-conservation.md
// describes.
//
// The two queues are the engine's two owners, with disjoint needs. The
// [Scheduler] is the admission pool: a demand-spawned set of workers that
// admit work through a permit gate and hand each admitted body to an
// executor, never running a body themselves. It receives nested dispatches
// whose inline try missed (Postpone), and it owns the only timed work in
// the system, funnel flushes with deadlines, which its timer drains into the
// engine when due. [Governed] is a wave's queue: its work is the wave's skim
// handling, accepted onto it from any goroutine and driven by whoever skims,
// drains, or helps the wave; it owns the only governor, the gate
// ([Governed.Admit]) that parks a top-level submitter while the wave's own
// backlog is at the threshold and releases the parked submitters one at a
// time by chain.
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
