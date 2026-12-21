// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

// Package workq is the work-queue layer of the framework: one engine, the
// scheduler built on it, and the contract a work item runs under.
//
// The engine ([Accepted]) is a queue of fresh work with a waiter set for the
// workers that find nothing to do, and a relay through which a resource
// delivers an item it had refused. A work that a resource refuses does not
// come back to its queue: it rests at the resource, registered, and the
// resource's completion wake carries the item back through the queue's
// relay to a parked worker, which attempts that item and nothing else. A
// pass attempts what a wake delivered, then fresh work, then parks; a wake
// ends the park and the pass runs again. Every item is fresh, being
// attempted, or registered at a resource that owes it a delivery. The wake's
// settlement — the relay, held wakes, the delivered attempt's consume or
// forward — is what docs/notification-conservation.md describes.
//
// The engine has two owners with disjoint needs. A wave's queue is an
// Accepted as it stands: its work is the wave's skim handling, accepted onto
// it from any goroutine and driven by whoever skims, drains, or helps the
// wave; it mints no workers, so a delivery that finds no driver parked is
// refused and the bare item waits for the next pass. The [Scheduler] is the
// admission pool: a demand-spawned set of workers that admit work through a
// permit gate and hand each admitted body to an executor, never running a
// body themselves. A delivery that finds no worker parked is held as counted
// demand for the worker it spawns. The scheduler also owns the only timed
// work in the system, funnel flushes with deadlines, which its timer drains
// into the engine when due.
//
// A work item runs under a driver that answers two questions when a
// resource the item needs is busy: may it register for a delivery, and may
// it block ([Execution]). The engine's controller is one driver — it lets
// the item register with the queue's relay and attempts what the relay
// delivers; [Inline] is the one-shot driver for a dispatch made on the
// caller's goroutine, blocking ([Inline.Run]) or not ([Inline.Try]); and
// [Registering] is the nested dispatch's try, which lets the item register
// with a queue's relay and leaves it there on a miss.
//
// The design records are docs/plan/workq-split.md and docs/plan/hints.md.
package workq
