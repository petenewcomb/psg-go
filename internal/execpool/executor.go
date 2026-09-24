// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package execpool

import (
	"context"
	"time"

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
	handoff rdvq.Handoff[Task[E]]
	// registerDemand is pool.RegisterUnmetDemand, bound once so Accept allocates nothing.
	registerDemand rdvq.BacklogFunc
}

// NewExecutor constructs an executor pool. Per-worker environments are built by newState;
// each Task.Run is handed the E of the worker that runs it.
func NewExecutor[E any](newState func() E) *Executor[E] {
	x := &Executor[E]{}
	x.handoff.Init()
	x.pool = NewPool(func() *executorWorker[E] {
		return &executorWorker[E]{pool: x.pool, handoff: &x.handoff, ee: newState()}
	})
	x.registerDemand = x.pool.RegisterUnmetDemand
	return x
}

// PushBack hands task to an executor, blocking until one takes it or ctx is cancelled. If no
// executor is waiting it fires demand (block-as-demand): the producer parks holding the task
// and TrySpawn (capped) brings up an executor, which takes it directly — no buffer dwell.
// The cap means a burst of producers does not spawn a goroutine glut; the chain ramps as
// fast as executors actually pick work up.
func (x *Executor[E]) PushBack(ctx context.Context, task Task[E]) error {
	registered := false
	defer func() {
		if registered {
			// The demand this PushBack registered is now met (delivered) or withdrawn (ctx
			// cancelled) — either way the producer is no longer waiting.
			x.pool.UnregisterUnmetDemand()
		}
	}()

	var err error
	delivered := x.handoff.PushBackFunc(task, func(waitCh <-chan rdvq.Nudge) bool {
		// selectFn runs only when no executor was waiting — i.e. the producer is about to
		// park. Register unmet demand once (on the first park) so the pool spawns toward it.
		if !registered {
			registered = true
			x.pool.RegisterUnmetDemand()
		}
		var received bool
		received, err = rdvq.BasicWaitSelect(ctx, waitCh)
		return received
	})
	if delivered {
		return nil
	}
	return err
}

// Accept hands task to an executor without blocking: a waiting executor takes it directly,
// else it joins the backlog as unmet demand (registered before it can be taken; the
// executor that takes it unregisters), so the pool spawns toward it exactly as it does
// toward a parked PushBack. A caller that must not block uses it — a controller's pass, or
// a body on an executor goroutine, where a blocking PushBack waiting for another executor
// could deadlock.
func (x *Executor[E]) Accept(task Task[E]) {
	x.handoff.Accept(task, x.registerDemand)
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
	handoff *rdvq.Handoff[Task[E]]
	ee      E
	task    Task[E] // received in Wait, run in Work
}

// Wait blocks on the Handoff for the next task, composing the pool's idle channel and
// this worker's done channel (stop) into the receive select. It stashes the task and reports whether
// one arrived (false ⇒ idle-out or stop). A task taken from the backlog meets the demand
// Accept registered for it. A received task is the worker's commit to work (Run follows in
// Work and may block), so establish fires before Wait returns — after the demand is met,
// so the ramp does not spawn a successor for it.
func (w *executorWorker[E]) Wait(
	_ context.Context, done <-chan struct{}, idle <-chan time.Time, establish func(),
) bool {
	task, backlogged, ok := w.handoff.PopFrontFunc(func(
		inboxCh <-chan Task[E], backlogCh <-chan rdvq.Nudge,
	) (result rdvq.HandoffPopResult[Task[E]]) {
		select {
		case t := <-inboxCh:
			result.InboxEmptied(t)
		case <-backlogCh:
			result.BacklogReady()
		case <-idle:
			// idle scale-to-zero
		case <-done:
			// definitive teardown (Wait)
		}
		return result
	})
	if ok {
		if backlogged {
			w.pool.UnregisterUnmetDemand()
		}
		establish()
	}
	w.task = task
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
