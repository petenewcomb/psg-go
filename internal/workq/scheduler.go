// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package workq

// ─────────────────────────────────────────────────────────────────────────────
// Scheduler is the admission half of the dispatch/execution split (Phase 2b C2).
// It is a demand-spawned pool (execpool.Pool) of workers that admit work — never
// run user bodies — so a scheduler is always promptly available to take new work
// (the always-live-dispatcher invariant).
//
// Intake is the engine's Accept door for new admission work, and the
// engine's relay for admission work a permit pool delivers — an item that
// missed its permit rests at the pool, registered, and the pool's completion
// wake carries it to a parked worker or spawns one. Admission itself runs
// through the engine's pass (delivered → fresh): a worker's Wait drives one
// ExecuteOne (composing execpool's idle for scale-to-zero), which executes
// one admission scatter-work; that scatter-work, on success, hands the
// admitted body to the executor pool (a Handoff, in streampool). Work is
// therefore a no-op — ExecuteOne already did the admission in Wait.
//
// The scheduler is also the only queue that holds timed work: funnel flushes
// with deadlines. It keeps them in a delayq and owns the single timer that
// honors their deadlines; when the timer fires it drains the due items into the
// engine through Accept. Workers carry no deadline timers and scale fully to
// zero; the engine knows nothing about time.
// ─────────────────────────────────────────────────────────────────────────────

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/petenewcomb/streampool/internal/delayq"
	"github.com/petenewcomb/streampool/internal/execpool"
	"github.com/petenewcomb/streampool/internal/trace"
)

// Scheduler is the admission pool. Construct with [NewScheduler]; the zero value is
// not usable. Producers reach it through [Scheduler.Accept], [Scheduler.Relay],
// and the scheduled/timed methods; the consuming side is driven by the pool's own
// [schedulerWorker]s.
type Scheduler[N Notification] struct {
	pool *execpool.Pool[*schedulerWorker[N]]

	// accepted is the engine. The scheduler drives it via ExecuteOne;
	// admission scatter-works that miss a permit rest at the pool and come
	// back through the engine's relay on the completion wake.
	accepted Accepted[N]

	// scheduled holds [ScheduledWork] that is not yet due. Its lowering hook
	// re-arms timer, which fires at the earliest deadline and drains the due
	// items into accepted (deadlineFired). timer is nil until first armed;
	// timerMu serializes the arm against the authoritative-deadline read.
	scheduled delayq.Queue[ScheduledWork]
	timerMu   sync.Mutex
	timer     *time.Timer
}

// NewScheduler constructs an admission pool. The accepted engine reports
// its demand to the pool (see [Spawner]): a fresh push and a held wake are
// counted unmet demand.
func NewScheduler[N Notification]() *Scheduler[N] {
	s := &Scheduler[N]{}
	s.pool = execpool.NewPool(func() *schedulerWorker[N] {
		w := &schedulerWorker[N]{sched: s}
		w.pullFn = w.pull
		return w
	})
	s.accepted.Init(s.pool, nil)
	s.scheduled.Init(s.armTimer)
	return s
}

// ── Lifecycle (delegated to the pool) ─────────────────────────────────────────

func (s *Scheduler[N]) Acquire() { s.pool.Acquire() }
func (s *Scheduler[N]) Release() { s.pool.Release() }
func (s *Scheduler[N]) Wait()    { s.pool.Wait() }

// ── Producer side ─────────────────────────────────────────────────────────────

// Accept queues admission work w as fresh and wakes a scheduler, spawning one
// if none is parked; see [Accepted.Accept].
func (s *Scheduler[N]) Accept(w Work) { s.accepted.Accept(w) }

// Relay is the engine's relay, for a nested dispatch's [Registering] try:
// a work that misses its permit on the dispatcher's goroutine arms it, and
// the pool's completion delivers the item here.
func (s *Scheduler[N]) Relay() *Relay[N] { return s.accepted.Relay() }

// ── Scheduled / timed work (flush deadlines) ─────────────────────────────────

// Reschedule ensures w is scheduled to be accepted at at, returning whether
// it did so (false if w was already drained or claimed, meaning a flush for
// it is already in flight). A never-scheduled w is inserted; an already
// scheduled one has its time replaced. See [delayq.Queue.Reschedule]: a
// caller holding its own per-item lock learns, atomically with the queue
// state, whether w is still schedulable.
func (s *Scheduler[N]) Reschedule(w ScheduledWork, at time.Time) bool {
	return s.scheduled.Reschedule(w, at)
}

// ClaimForFlush arbitrates whether the caller may flush w out-of-band,
// returning true if so (false if w was already drained, i.e. a deadline-driven
// execution already claimed it). It removes any pending scheduled entry for w
// when granting the claim. See [delayq.Queue.ClaimForFlush].
func (s *Scheduler[N]) ClaimForFlush(w ScheduledWork) bool {
	return s.scheduled.ClaimForFlush(w)
}

// Unschedule drops w's deadline; a later Reschedule may set another. It returns false
// if w was already accepted or claimed. See [delayq.Queue.Unschedule].
func (s *Scheduler[N]) Unschedule(w ScheduledWork) bool {
	return s.scheduled.Unschedule(w)
}

// ForceFresh accepts w now, ahead of any deadline. It does not consult the
// scheduled queue, so it works for work that was never scheduled — e.g. a
// no-deadline funnel instance the end-of-work sweep flushes. The caller is
// responsible for any arbitration (the funnel sweep gates each push behind
// ClaimForFlush).
func (s *Scheduler[N]) ForceFresh(w Work) { s.Accept(w) }

// armTimer (re)arms the timer to fire at the earliest currently-known
// deadline, or stops it when nothing is scheduled. It is the delayq's
// lowering hook and the drain's re-arm. It reads the AUTHORITATIVE earliest
// from the delayq under timerMu (never a passed, possibly-stale value), so
// concurrent callers serialize and the last one always reflects the true
// earliest: a Reschedule that lowered the deadline can never be lost to a
// racing later re-arm. Lazily creates the timer on first use.
func (s *Scheduler[N]) armTimer() {
	s.timerMu.Lock()
	defer s.timerMu.Unlock()
	next := s.scheduled.NextDeadline()
	if next.IsZero() {
		if s.timer != nil {
			s.timer.Stop()
		}
		return
	}
	d := max(0, time.Until(next))
	if s.timer == nil {
		s.timer = time.AfterFunc(d, s.deadlineFired)
	} else {
		s.timer.Reset(d)
	}
}

// deadlineFired runs on the timer's goroutine when a deadline has come due:
// it drains every due item into the engine through Accept — each push wakes
// a parked worker or spawns one — and re-arms for the next deadline. A
// spurious fire (the item was claimed or drained by another route) finds
// nothing due and only re-arms. The drain runs no user code: a delayq pop
// loop and nbcq pushes.
func (s *Scheduler[N]) deadlineFired() {
	due, _ := s.scheduled.Drain(time.Now(), nil)
	for _, w := range due {
		s.accepted.Accept(w)
	}
	s.armTimer()
}

// ── Consumer side: the scheduler worker (an execpool.Worker) ──────────────────

// schedulerWorker drives the accepted engine on behalf of one pool goroutine. The
// execpool.Pool runs `for { Wait; Work } ; Close`; the scheduler does all its work in
// Wait (one ExecuteOne) and leaves Work empty, because admission + the body handoff
// both happen inside ExecuteOne's work.Execute.
type schedulerWorker[N Notification] struct {
	sched *Scheduler[N]

	// pullFn is the bound pull (the AddWorkFunc ExecuteOne calls), cached to avoid a
	// per-Wait closure alloc.
	pullFn AddWorkFunc[N]

	// session is the worker's session on the engine for the current Wait. The
	// engine mints workers, so the session counts nothing.
	session Session[N]

	// idleCh is execpool's idle channel for the current Wait, read by pull.
	idleCh <-chan time.Time
	// doneCh is this worker's stop channel for the current Wait, read by pull.
	doneCh <-chan struct{}
}

// Wait drives one ExecuteOne: it finds and executes a single admission item
// (delivered → fresh), composing execpool's idle and done channels for
// scale-to-zero and teardown. The admission runs under poolCtx — the work it
// admits outlives this worker, so the worker's own stop signal (done) must not
// be what that work descends from.
// It returns true to continue the loop and false to stop (idle
// scale-to-zero, pool teardown, or ctx cancel). An admission item's own
// error — a resource-authored refusal — ends that item, which the engine
// freed; the worker goes on. The worker's commit point is inside the drive
// — just before the first admission body runs, which may block — so
// establish rides ExecuteOne's onSecure seam.
func (w *schedulerWorker[N]) Wait(
	poolCtx context.Context, done <-chan struct{}, idle <-chan time.Time, establish func(),
) bool {
	w.idleCh, w.doneCh = idle, done
	w.session.Begin(&w.sched.accepted)
	defer w.session.End()
	err := w.session.ExecuteOne(poolCtx, w.pullFn, SecureFunc(establish))
	switch {
	case err == nil:
		return true
	case errors.Is(err, ErrEndOfWork), poolCtx.Err() != nil:
		return false
	default:
		trace.Logf(poolCtx, "workq.schedulerWorker.Wait", "admission item failed: %v", err)
		return true
	}
}

// Work is a no-op: Wait's ExecuteOne already admitted the item (and handed any body to
// the executor). The execpool.Worker contract still calls it once per Wait==true.
func (w *schedulerWorker[N]) Work(context.Context) {}

// Close releases per-worker resources. The scheduler holds none beyond the pool-owned
// idle timer, so this is currently empty.
func (w *schedulerWorker[N]) Close(context.Context) {}

// pull is the AddWorkFunc ExecuteOne invokes when nothing waits to be
// attempted: the scheduler's park, selecting over the notification channel
// (a delivery, or fresh work), execpool's idle, this worker's done, and ctx. Flush
// deadlines are NOT watched here — the scheduler's timer accepts a due flush,
// and that wakes a worker via the notification channel.
func (w *schedulerWorker[N]) pull(ctx context.Context, notificationCh <-chan N) (r AddWorkResult[N]) {
	// Workers idle-exit (scale to zero) freely; a flush deadline is honored by
	// the scheduler's timer, whose Accept spawns a worker when one comes due.
	// No per-worker idle-exit suppression.
	select {
	case n := <-notificationCh:
		// The wake rides up to the driving controller, which owns its settle.
		r.Notified(n)
	case <-w.idleCh:
		// idle scale-to-zero: tell ExecuteOne to stop.
		r.Failed(ErrEndOfWork)
	case <-w.doneCh:
		// pool teardown (it closes this worker's done channel): stop this worker.
		r.Failed(ErrEndOfWork)
	case <-ctx.Done():
		// the admission context was cancelled: stop this worker.
		r.Failed(ErrEndOfWork)
	}
	return r
}
