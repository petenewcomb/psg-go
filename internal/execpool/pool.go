// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

// Package execpool provides a demand-spawned, idle-exiting goroutine pool whose per-worker
// behavior is supplied as a [Worker]. The pool owns the hard part — the spawn ramp, the
// idle scale-to-zero, the refcount/[Pool.Wait] lifecycle, and the per-worker context
// — and drives each worker through a fixed loop: Wait for work, Work it, repeat, Close on
// exit. The work source, what "work" means, and how the worker finds its environment all
// live in the Worker, so one [Pool] backs both halves of the dispatch/execution split: the
// [Executor] here (its Worker waits on an rdvq.Handoff) and the scheduler (its Worker waits
// on a workq.Queue — built on this same Pool in package workq).
//
// Spawning is demand-driven and CAPPED. A demand source registers unmet demand via
// [Pool.RegisterUnmetDemand] when a work item can't be placed on a waiting worker (the
// Executor's is block-as-demand: a PushBack that found no waiting executor) and
// [Pool.UnregisterUnmetDemand] when that item is taken or withdrawn. The pool spawns while
// unmet demand exceeds in-flight spin-ups, bounded by a spawn-concurrency cap; each worker
// that establishes — commits to its first work, or exits without ever committing — frees a
// spin-up slot and re-evaluates, so the ramp converges exactly on outstanding demand — no
// over-shoot. The spawn that follows that re-evaluation waits for the pacer first: workers
// that wait there with an item come back and take the items behind them, so a burst does
// not get a worker for each item. The cap matters independently of any upstream backpressure: goroutine spin-up
// has real latency, so committing a burst at once steals CPU from in-flight work, delays
// the very pickup it is spawning for, and leaves a glut of parked goroutines — because
// during spin-up existing workers finish and become ready to absorb the demand. A parked,
// not-yet-established worker is itself standby capacity, so holding the spawn slot while it
// waits is what lets that capacity soak up demand before more goroutines are committed. The
// slot must drop the moment the worker stops being standby: its work may block indefinitely
// (an admission body draining a nested wave, a blocking post), and a slot pinned across
// that would silence the very spawn requests (RegisterUnmetDemand) that could supply the worker
// the blocked work waits on. The pool cannot see the commit point — for a scheduler it is
// inside Wait, before a body runs — so Wait receives the release and the Worker owns the
// call (see [Worker]).
package execpool

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/petenewcomb/streampool/internal/pacer"
	"github.com/petenewcomb/streampool/internal/timerp"
	"github.com/petenewcomb/streampool/internal/trace"
	"github.com/petenewcomb/streampool/internal/wavestate"
)

// Worker is the per-worker behavior a [Pool] drives. The pool runs the loop
// `for { Wait; Work } ; Close` on one goroutine, so a Worker is single-threaded and may
// hold mutable state between calls (e.g. the work item Wait received, to run in Work).
//
//   - Wait blocks until work is available — the point at which the worker is idle and
//     ready (for the scheduler this is where work is added to it) — composing its own
//     select with the supplied idle and done channels. It stashes the received work for
//     Work and returns true; on idle-timeout or stop it returns false and the pool exits
//     the loop.
//   - Work executes the work Wait received.
//   - Close tears the worker down. The pool guarantees it never touches the Worker after
//     Close, so a Worker may recycle itself there.
//
// establish releases the worker's spin-up slot, and the Worker MUST call it the moment it
// commits to work — takes an item it will run, before anything that might block on that
// item's behalf — because until then the worker counts as standby capacity suppressing
// further spawns, and past then a pinned slot silences the spawn requests its own blocked
// work may depend on. It is idempotent; call it at every commit and let the pool latch the
// first, which can wait for the pacer before it spawns a successor. A worker that never
// commits needs no call — the pool releases the slot when the worker exits.
//
// poolCtx is the pool's own context, shared by every worker: what a worker's work
// descends from, and what it reports cancellation by. done is this worker's private
// stop channel, closed when poolCtx is done. It is a bare channel, not a context, so
// nothing derives from it and its life ends with the worker's — where poolCtx's does
// not, since work a worker admits (a due funnel flush, say) runs on elsewhere after
// the worker exits.
type Worker interface {
	Wait(poolCtx context.Context, done <-chan struct{}, idle <-chan time.Time, establish func()) bool
	Work(poolCtx context.Context)
	Close(poolCtx context.Context)
}

// Pool is the demand-spawned, idle-exiting goroutine pool. Construct with [NewPool]; the
// zero value is not usable.
type Pool[W Worker] struct {
	// newWorker builds a fresh Worker for a spawning goroutine (it may return a pooled one,
	// since Close releases the prior occupant). Supplied by the concrete pool.
	newWorker func() W

	workers sync.WaitGroup // every live worker goroutine

	// demand counts registered units of unmet demand — work that couldn't be placed on a
	// waiting worker and is awaiting one. The pool spawns toward it; sources balance
	// Register/UnregisterUnmetDemand.
	demand wavestate.InFlightCounter

	// spawning counts workers between spawn and the result of their first Wait (a
	// de-stampede that bounds simultaneous spin-ups, not the total worker count).
	spawning wavestate.InFlightCounter

	// lifecycle, all guarded by mu:
	//   refs    — number of active referrers.
	//   waiting — a Wait is outstanding; stop workers when refs hits zero.
	//   poolCtx — cancelled to tell workers to exit, re-armed for reuse. Each worker
	//             captures the current poolCtx at spawn, so a re-arm never reaches an
	//             already-running one.
	mu         sync.Mutex
	refs       int
	waiting    bool
	poolCtx    context.Context //nolint:containedctx // the teardown signal workers derive their ctx from
	poolCancel context.CancelFunc
}

// NewPool constructs a pool whose goroutines are driven through newWorker's Workers. It
// takes no settings: worker behavior is fixed (see workerIdleTimeout / spawnConcurrencyLimit).
//
//nolint:contextcheck // background context used only for tracing
func NewPool[W Worker](newWorker func() W) *Pool[W] {
	traceRegion := "execpool.NewPool"
	defer trace.StartRegion(context.Background(), traceRegion).End()
	// poolCancel is stored on the Pool and called by stopWorkers (Wait/Release teardown);
	// gosec's intraprocedural check can't see that cross-method call.
	//nolint:gosec // G118: poolCancel stored and called in stopWorkers
	poolCtx, poolCancel := context.WithCancel(context.Background())
	p := &Pool[W]{newWorker: newWorker, poolCtx: poolCtx, poolCancel: poolCancel}
	trace.Logf(context.Background(), traceRegion, "Pool=%p", p)
	return p
}

// ── Refcount + definitive quiesce ────────────────────────────────────────────

// Acquire registers a new referrer. On a 0→1 transition it re-arms a poolCtx a prior Wait
// cancelled, so freshly spawned workers aren't instantly stopped.
func (p *Pool[W]) Acquire() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.refs == 0 {
		p.rearmStop()
	}
	p.refs++
}

// Release drops a referrer. It stops the workers only when this is the last referrer AND a
// Wait is outstanding; otherwise workers persist and idle-scale-to-zero on their own.
func (p *Pool[W]) Release() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.refs--
	if p.refs < 0 {
		panic("execpool: Release with no outstanding referrer")
	}
	if p.refs == 0 && p.waiting {
		p.stopWorkers()
	}
}

// Wait performs the definitive quiesce+join: if no referrer is outstanding it stops the idle
// workers now, otherwise the final Release stops them; either way it blocks until every
// worker goroutine has exited. It does NOT cancel running work — it waits for referrers to
// finish on their own (so a referrer that never releases blocks it forever, like
// sync.WaitGroup.Wait). The pool is reusable afterward.
func (p *Pool[W]) Wait() {
	p.mu.Lock()
	if p.refs == 0 {
		p.stopWorkers() // nothing in flight: stop idle workers now
	} else {
		p.waiting = true // the last Release will stop them
	}
	p.mu.Unlock()

	p.workers.Wait()

	p.mu.Lock()
	p.waiting = false
	p.rearmStop() // ready for reuse
	p.mu.Unlock()
}

// stopWorkers cancels poolCtx (idempotent), waking idle/blocked workers to exit. Caller
// holds p.mu.
func (p *Pool[W]) stopWorkers() {
	p.poolCancel()
}

// rearmStop replaces a cancelled poolCtx with a fresh one so the pool can be reused. Caller
// holds p.mu.
func (p *Pool[W]) rearmStop() {
	if p.poolCtx.Err() != nil {
		//nolint:gosec // G118: prior poolCancel already called (poolCtx cancelled)
		p.poolCtx, p.poolCancel = context.WithCancel(context.Background())
	}
}

// ── Spawning (capped, demand-driven) ──────────────────────────────────────────

// RegisterUnmetDemand records one work item that couldn't be placed on a waiting worker and
// spawns toward it (capped). Each call must be balanced by exactly one UnregisterUnmetDemand
// when the item is taken by a worker or withdrawn (e.g. the producer's ctx is cancelled).
//
// The spawn does not wait for the pacer: the caller is to have waited before the call. A
// caller that cannot wait where it registers makes a spawn that the pacer did not order.
func (p *Pool[W]) RegisterUnmetDemand() {
	p.demand.Increment()
	p.maybeSpawn(false)
}

// countUnmetDemand is the first half of RegisterUnmetDemand, for a source that records the
// demand before its item can be taken and spawns toward it (maybeSpawn) once the item is
// where a worker can find it.
func (p *Pool[W]) countUnmetDemand() {
	p.demand.Increment()
}

// UnregisterUnmetDemand records that a unit of unmet demand was met (a worker took it) or
// withdrawn. It does not stop an in-flight spin-up — a spawned worker that finds no work
// idles out — it just keeps the demand count honest so the ramp stops at the right size.
func (p *Pool[W]) UnregisterUnmetDemand() {
	p.demand.Decrement()
}

// maybeSpawn spawns one worker if there is unmet demand and the spawn-concurrency cap has a
// free slot. It is called on every demand event (RegisterUnmetDemand) and whenever a worker
// frees a slot by establishing (runWorker), so the pool ramps one spin-up at a time toward
// outstanding demand and no further. (A racy spawn for demand that just vanished simply
// idles out — harmless.) pace is for a spawn the caller has not already waited for the pacer
// for: an establishing worker's.
func (p *Pool[W]) maybeSpawn(pace bool) {
	if p.demand.IsZero() {
		return // no unmet demand
	}
	if p.spawning.IncrementIfUnder(spawnConcurrencyLimit) {
		p.spawnWorker(pace)
	}
}

// spawnWorker starts a worker in the spawn slot the caller took. pace makes it wait for the
// pacer first: a spawn is new work, also when the worker it answers is one that waits for
// the pacer itself. If the demand was met meanwhile it gives the slot back instead, and
// re-evaluates, as an establishing worker does. Every worker gets a start signal.
func (p *Pool[W]) spawnWorker(pace bool) {
	if pace {
		if hook := spawnHook.Load(); hook != nil {
			(*hook)()
		}
		pacer.Wait()
		if p.demand.IsZero() {
			p.spawning.Decrement()
			p.maybeSpawn(false)
			return
		}
	}
	start := newStart()
	// Capture the current poolCtx so a later re-arm (reuse after Wait) never reaches this
	// worker — it will have exited on the context it was born with.
	p.mu.Lock()
	poolCtx := p.poolCtx
	p.mu.Unlock()
	p.workers.Add(1)
	if start != nil {
		start.Pending()
	}
	go p.runWorker(poolCtx, start)
}

// runWorker is a worker goroutine. start is signaled first.
//
//nolint:contextcheck // poolCtx is the captured spawn-time pool context by design
func (p *Pool[W]) runWorker(poolCtx context.Context, start pacer.Start) {
	if start != nil {
		start.Signal()
	}
	defer p.workers.Done()
	traceRegion := "execpool.Pool.runWorker"
	defer trace.StartRegion(context.Background(), traceRegion).End()

	w := p.newWorker()

	// This worker's private stop channel, closed when poolCtx is done. Every Wait
	// selects on it, and a select locks each channel it names, so the pool's one
	// Done channel would put every worker's every wait through a single runtime
	// lock. A bare channel, not a context: nothing can derive from it, so ending
	// its life here cannot reach work this worker admitted and handed on.
	done := make(chan struct{})
	defer context.AfterFunc(poolCtx, func() { close(done) })()

	// Hold the spawn-concurrency slot from spawn until this worker establishes — commits to
	// its first work (the Worker calls establish at that moment; see [Worker]) — or exits
	// without ever committing (the deferred call below). establish frees the slot exactly
	// once (latched) and re-evaluates demand — spawning a successor only if unmet demand
	// still exceeds in-flight spin-ups. Holding the slot while the worker waits is
	// deliberate: a parked, not-yet-established worker is standby capacity, so the cap
	// should suppress new spawns until it commits.
	spawning := true
	establish := func() {
		if spawning {
			spawning = false
			p.spawning.Decrement()
			p.maybeSpawn(true)
		}
	}
	defer establish() // the worker exited without committing: settle the slot

	// One pooled idle timer (no per-Wait alloc). It is armed before each Wait and counts
	// only while the worker is idle; a long Work leaves it to fire into the channel, drained
	// by the next Reset, so busy time never counts toward the idle window.
	idle := timerp.Get()
	defer timerp.Put(idle)

	for {
		timerp.Reset(idle, workerIdleTimeout)
		if !w.Wait(poolCtx, done, idle.C, establish) {
			break // idled out or stopped
		}
		w.Work(poolCtx)
	}
	w.Close(poolCtx)
}

// newStart returns an empty start signal for a goroutine about to be made runnable.
func newStart() pacer.Start {
	start := pacer.NewStart()
	if hook := startHook.Load(); hook != nil {
		(*hook)(start)
	}
	return start
}

// Test hooks, nil outside tests. They are atomic because workers run while a test sets
// them.
var (
	callHook  atomic.Pointer[func()]            // before a call's pacer wait
	spawnHook atomic.Pointer[func()]            // before an establishing spawn's pacer wait
	startHook atomic.Pointer[func(pacer.Start)] // on each start signal handed out
)

// ── Fixed worker-behavior tuning (not user-facing) ──────────────────────────

// workerIdleTimeout is how long a worker waits with no work before exiting (scale-to-zero).
// Fixed, not tunable — a sensible default serves all workloads.
const workerIdleTimeout = 1 * time.Second

// spawnConcurrencyLimit caps how many workers may be spinning up simultaneously (bounds
// burst spawn, not total workers). The slot is held from spawn until the worker commits to
// its first work, so the chain ramps the count as fast as work is actually picked up and no
// faster.
const spawnConcurrencyLimit = 1
