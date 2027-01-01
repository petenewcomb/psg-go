// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package execpool

import (
	"context"
	"sync"
	"time"

	"github.com/petenewcomb/streampool/internal/pacer"
	"github.com/petenewcomb/streampool/internal/rdvq"
)

// Task is a unit of executable work run by an executor. Run executes the body against the
// per-worker execution environment E and is responsible for ALL of its own cleanup (a Task
// that pools itself does so at the end of Run). The executor calls Run exactly once per
// handed-off Task and never touches the Task otherwise — Run is the entire contract.
type Task[E any] interface {
	Run(ee E)
}

// Executor is the execution half of the dispatch/execution split: a [Pool] of workers that
// run blocking [Task] bodies handed to them over a rendezvous with a backlog. It may block —
// that is its job — so the schedulers that hand work here are never stuck behind a body.
// Construct with [NewExecutor]; the zero value is not usable.
type Executor[E any] struct {
	pool    *Pool[*executorWorker[E]]
	handoff rdvq.Handoff[launch[E]]
	// countDemand is pool.countUnmetDemand, bound once so Accept allocates nothing.
	countDemand rdvq.BacklogFunc
	// backlogStarts holds the start signals of tasks that joined the backlog, each given
	// by the worker that takes its task (Accept). They are kept out of the pacer's pending
	// starts: a spawn waits for the pacer, and a backlog task's start may need that very
	// spawn, so only a hand-off waits for one (pace).
	backlogStarts sync.Pool
}

// launch is what the handoff carries: a task and, on a delivery, the start signal of the
// worker the delivery makes runnable.
type launch[E any] struct {
	task  Task[E]
	start pacer.Start
}

// pace is the wait at the start of each hand-off call: the call intends to make one
// goroutine runnable — a parked worker, or a spawned one — so it waits for the pacer once,
// holding no worker, before its first attempt; and it waits for one task that joined the
// backlog earlier to be taken, if any is pending, so a backlog does not fill unpaced while
// the pool ramps (PN 2026-12-11). Nothing a backlog task needs waits for a hand-off: the
// workers that take it, and their spawns, wait only for the pacer. A spawn the call then
// makes follows at once and does not wait again.
func (x *Executor[E]) pace() {
	if hook := callHook.Load(); hook != nil {
		(*hook)()
	}
	pacer.Wait()
	if s, _ := x.backlogStarts.Get().(pacer.Start); s != nil {
		s.Await()
	}
}

// claimLaunch is the handoff's claim seam: the sender has claimed a parked worker, which
// the delivery will make runnable, so it hands the worker a start signal to give — the
// one the launch carries, if the sender made it one ([Executor.Accept]).
func claimLaunch[E any](l launch[E]) launch[E] {
	if l.start == nil {
		l.start = newStart()
	}
	l.start.Pending()
	return l
}

// signalLaunch is the handoff's received seam: the worker gives the start signal of each
// delivery it receives, as soon as it has it.
func signalLaunch[E any](l launch[E]) {
	l.start.Signal()
}

// NewExecutor constructs an executor pool. Per-worker environments are built by newState;
// each Task.Run is handed the E of the worker that runs it.
func NewExecutor[E any](newState func() E) *Executor[E] {
	x := &Executor[E]{}
	x.handoff.Init()
	x.pool = NewPool(func() *executorWorker[E] {
		return &executorWorker[E]{pool: x.pool, handoff: &x.handoff, ee: newState()}
	})
	x.countDemand = x.pool.countUnmetDemand
	return x
}

// Canceler is the part of a [context.Context] that a blocked [Executor.PushBack] needs.
// Done is called only by a PushBack that is about to park.
type Canceler interface {
	Done() <-chan struct{}
	Err() error
}

// PushBack hands task to an executor, blocking until one takes it or c is cancelled. If no
// executor is waiting it fires demand (block-as-demand): the producer parks holding the task
// and TrySpawn (capped) brings up an executor, which takes it directly — no buffer dwell.
// The cap means a burst of producers does not spawn a goroutine glut; the chain ramps as
// fast as executors actually pick work up.
func (x *Executor[E]) PushBack(c Canceler, task Task[E]) error {
	registered := false
	defer func() {
		if registered {
			// The demand this PushBack registered is now met (delivered) or withdrawn (c
			// cancelled) — either way the producer is no longer waiting.
			x.pool.UnregisterUnmetDemand()
		}
	}()

	x.pace()
	var err error
	l := launch[E]{task: task}
	delivered := x.handoff.PushBackFunc(l, func(waitCh <-chan rdvq.Nudge) (n rdvq.Nudge, received bool) {
		// selectFn runs only when no executor was waiting — i.e. the producer is about to
		// park. Register unmet demand once (on the first park) so the pool spawns toward it.
		if !registered {
			registered = true
			x.pool.RegisterUnmetDemand()
		}
		select {
		case n = <-waitCh:
			return n, true
		case <-c.Done():
			err = c.Err()
			return n, false
		}
	}, claimLaunch[E])
	if delivered {
		return nil
	}
	return err
}

// Accept hands task to an executor without waiting for one: a waiting executor takes it
// directly, else it joins the backlog as unmet demand (registered before it can be taken;
// the executor that takes it unregisters), so the pool spawns toward it exactly as it does
// toward a parked PushBack. A caller that must not block on executors uses it — a
// controller's pass, or a body on an executor goroutine, where a blocking PushBack waiting
// for another executor could deadlock.
//
// A task that joins the backlog leaves a start for the next hand-off to wait on (pace): the
// worker that takes it from the backlog signals it, so the next hand-off waits for work
// admitted earlier to begin. Without it a cold executor, ramping one spawn at a time, let
// submits fill the backlog unpaced (PN 2026-12-11). The wait cannot depend on the waiter:
// the backlog registered demand, the pool spawns toward demand without limit, spawns wait
// only for the pacer, and the spawn in flight frees its slot as soon as it takes a task.
func (x *Executor[E]) Accept(task Task[E]) {
	x.pace()
	start := newStart()
	if x.handoff.Accept(launch[E]{task: task, start: start}, x.countDemand, claimLaunch[E]) {
		if start != nil {
			x.backlogStarts.Put(start)
		}
		x.pool.maybeSpawn(false)
	}
}

// Acquire, Release, and Wait are the executor's lifecycle, delegated to the underlying pool.
func (x *Executor[E]) Acquire() { x.pool.Acquire() }
func (x *Executor[E]) Release() { x.pool.Release() }
func (x *Executor[E]) Wait()    { x.pool.Wait() }

// executorWorker is the executor's [Worker]: it waits on the shared Handoff, runs the task
// it receives, and is single-threaded (one goroutine), so it stashes the received task
// between Wait and Work.
type executorWorker[E any] struct {
	pool    *Pool[*executorWorker[E]]
	handoff *rdvq.Handoff[launch[E]]
	ee      E
	task    Task[E] // received in Wait, run in Work
}

// Wait blocks on the Handoff for the next task, composing the pool's idle channel and
// this worker's done channel (stop) into the receive select. It stashes the task and reports whether
// one arrived (false ⇒ idle-out or stop). A task taken from the backlog meets the demand
// Accept registered for it. A received task is the worker's commit to work (Run follows in
// Work and may block), so establish fires before Wait returns — after the demand is met,
// so the ramp does not spawn a successor for it, and after the worker has given the start
// signal of each delivery it received, so a successor's spawn, which waits for the pacer,
// never waits for this worker.
func (w *executorWorker[E]) Wait(
	_ context.Context, done <-chan struct{}, idle <-chan time.Time, establish func(),
) bool {
	l, backlogged, ok := w.handoff.PopFrontFunc(func(
		inboxCh <-chan rdvq.Delivery[launch[E]],
	) (result rdvq.HandoffPopResult[launch[E]]) {
		select {
		case d := <-inboxCh:
			result.Received(d)
		case <-idle:
			// idle scale-to-zero
		case <-done:
			// definitive teardown (Wait)
		}
		return result
	}, signalLaunch[E])
	if ok {
		if backlogged {
			l.start.Signal() // a backlog pop bypasses the received seam
			w.pool.UnregisterUnmetDemand()
		}
		establish()
	}
	w.task = l.task
	return ok
}

// Work runs the task Wait received against this worker's environment.
func (w *executorWorker[E]) Work(_ context.Context) {
	task := w.task
	w.task = nil
	task.Run(w.ee)
}

// Close has nothing to release: the env is reused for this worker's whole life and a Task
// frees itself in Run. (A pooled executorWorker would recycle here.)
func (w *executorWorker[E]) Close(_ context.Context) {}
