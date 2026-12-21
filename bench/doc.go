// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

// Package bench holds head-to-head comparison benchmarks of streampool against
// other Go concurrency / worker-pool frameworks (and stdlib baselines).
//
// It is a SEPARATE module (see go.mod) on purpose: the third-party frameworks it
// compares against — and their licenses — stay out of the main streampool
// module's dependency graph. The benchmarks live in _test.go files; this file
// exists only to give the module a buildable package and a home for shared,
// non-test helpers as the suite grows.
//
// # What we measure, and why
//
// Go pool libraries (ants, pond, tunny, …) compete on throughput (tasks/sec) and
// memory (B/op, allocs/op, peak goroutines) — bounding goroutine explosion is
// their whole pitch. None benchmark TAIL LATENCY under heavy-tailed blocking
// work, because the operational pain there ("a slow body backs up the dispatcher
// and amplifies the tail") is exactly what streampool's dispatch/execution split
// is built to avoid. So this suite reports BOTH:
//
//   - competitors' turf — throughput, B/op, allocs/op, peak goroutines, so the
//     numbers are legible next to theirs;
//   - our turf — p50/p99/p99.9/max of dispatch latency and end-to-end latency
//     under heavy-tailed blocking I/O, swept across P:D (offered-load : capacity)
//     regimes, where a naive bounded pool's dispatch tail tracks the body tail
//     but streampool's stays flat.
//
// # Bodies, and what throughput means
//
// A task's body occupies its slot for a nominal duration, and the bodies differ
// in what ends them: a sleep ends when the Go scheduler services its timer, up
// to a millisecond late and sooner the busier the scheduler is; a work body ends
// when it has done a fixed amount of computation, calibrated once per process
// to take its nominal duration on an idle processor, and occupies a processor.
// The calibration follows the processor's clock, which can change during a run
// unless the operating system pins the frequency. How late a sleep ends
// therefore depends on the admission pattern of the system under test, and
// raw tasks/sec rewards a system for keeping the scheduler busy. Every cell
// reports the mean nominal body, the mean and p99 overshoot, and — where every
// slot is always occupied — the idle gap (one body's end to the next body's
// start on a slot: the system's own cost) and the throughput normalized to the
// nominal body. A conclusion that holds under every body is about the system;
// one that holds under a single body is about that body's wake path. See
// docs/plan/bench-body-fidelity.md. GOMAXPROCS=1 (go test -cpu 1) is part of
// every campaign: the sweep scales from GOMAXPROCS.
//
// The baselines are the apples-to-apples controls: unbounded goroutines (memory
// blows up), a channel semaphore, and a naive fixed worker pool (the
// "dispatcher-pinned, no split" stand-in). External frameworks slot in alongside
// them through the same [dispatcher] interface.
//
// The inline SUT runs each task on its producer, with no dispatch at all: it is
// the bound calibration. Every cell reports cpu-us/task (the process's CPU over
// the measured window, per task), cpu-util, and bg-share (the share of that CPU
// an idle process would have used anyway). cpu-us/task minus inline's in its
// heavy-overload cell (the bound) is a dispatcher's own cost per task only for
// CPU-bound bodies: a sleep or kernel body costs less per task when many run at
// once (the runtime batches timers and netpoll), so for those bodies the
// distance from the bound is read in throughput, not CPU.
package bench
