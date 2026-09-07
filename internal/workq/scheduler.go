// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package workq

// ─────────────────────────────────────────────────────────────────────────────
// Scheduler is the admission half of the dispatch/execution split (Phase 2b C2).
// It is a demand-spawned pool (execpool.Pool) of workers that admit work — never
// run user bodies — so a scheduler is always promptly available to take new work
// (the always-live-dispatcher invariant).
//
// Intake is an unbuffered rdvq.Handoff (`incoming`): producers PushBack admission
// work, scheduler workers PopFront it. The Handoff's block-as-demand IS the pool's
// spawn signal (Post's selectFn fires RegisterUnmetDemand, mirroring
// execpool.Executor.PushBack) — there is no separate demand counter. Admission
// itself runs through the existing Accepted priority engine (fresh → postponed):
// a worker's Wait drives one ExecuteOne (composing execpool's idle for
// scale-to-zero), which executes one admission scatter-work; that scatter-work, on
// success, hands the admitted body to the executor pool (a SEPARATE Handoff, in
// streampool) and, on a permit miss, postpones onto Accepted. Work is therefore a
// no-op — ExecuteOne already did the admission in Wait.
//
// The scheduler is also the only queue that holds timed work: funnel flushes
// with deadlines. It keeps them in a delayq and owns the single timer that
// honors their deadlines; when the timer fires it drains the due items into the
// engine through Accept. Workers carry no deadline timers and scale fully to
// zero; the engine knows nothing about time.
// ─────────────────────────────────────────────────────────────────────────────

import (
	"context"
	"sync"
	"time"

	"github.com/petenewcomb/streampool/internal/delayq"
	"github.com/petenewcomb/streampool/internal/execpool"
	"github.com/petenewcomb/streampool/internal/rdvq"
)

// Scheduler is the admission pool. Construct with [NewScheduler]; the zero value is
// not usable. Producers reach it through [Scheduler.Post] and the scheduled/timed
// methods; the consuming side is driven by the pool's own [schedulerWorker]s.
type Scheduler[N Notification] struct {
	pool *execpool.Pool[*schedulerWorker[N]]

	// incoming is the producer→scheduler intake: an unbuffered rendezvous whose
	// block-as-demand spawns scheduler workers (see [Scheduler.Post]).
	incoming rdvq.Handoff[Work[N]]

	// accepted is the fresh/postponed priority engine. The scheduler drives it
	// via ExecuteOne; admission scatter-works that miss a permit postpone here
	// and are retried on a permit-free / governor-clear wake.
	accepted Accepted[N]

	// scheduled holds [ScheduledWork] that is not yet due. Its lowering hook
	// re-arms timer, which fires at the earliest deadline and drains the due
	// items into accepted (deadlineFired). timer is nil until first armed;
	// timerMu serializes the arm against the authoritative-deadline read.
	scheduled delayq.Queue[ScheduledWork[N]]
	timerMu   sync.Mutex
	timer     *time.Timer
}

// NewScheduler constructs an admission pool. The Accepted engine's internal
// demand signal (batch-fresh accumulation, Accept) is wired to
// [Scheduler.ensureWorker] so a push with no parked worker brings one up.
func NewScheduler[N Notification]() *Scheduler[N] {
	s := &Scheduler[N]{}
	s.incoming.Init()
	s.accepted.Init(s.ensureWorker)
	s.scheduled.Init(s.armTimer)
	s.pool = execpool.NewPool(func() *schedulerWorker[N] {
		w := &schedulerWorker[N]{sched: s}
		w.pullFn = w.pull
		return w
	})
	return s
}

// ── Lifecycle (delegated to the pool) ─────────────────────────────────────────

func (s *Scheduler[N]) Acquire() { s.pool.Acquire() }
func (s *Scheduler[N]) Release() { s.pool.Release() }
func (s *Scheduler[N]) Wait()    { s.pool.Wait() }

// ── Producer side ─────────────────────────────────────────────────────────────

// Post hands admission work w to a scheduler, blocking until one takes it or ctx is
// cancelled. If no scheduler is waiting it fires demand (block-as-demand): the
// producer parks holding w and a scheduler is spawned, which takes it directly — no
// buffer dwell. Because schedulers never run user bodies, a parked producer rendezvous
// is short (a scheduler is always promptly available or quickly spawned). Mirrors
// [execpool.Executor.PushBack].
func (s *Scheduler[N]) Post(ctx context.Context, w Work[N]) error {
	registered := false
	defer func() {
		if registered {
			// The demand this Post registered is now met (delivered) or withdrawn
			// (ctx cancelled) — the producer is no longer waiting.
			s.pool.UnregisterUnmetDemand()
		}
	}()

	var err error
	delivered := s.incoming.PushBackFunc(w, func(waitCh <-chan rdvq.Nudge) bool {
		// selectFn runs only when no scheduler was waiting — i.e. the producer is
		// about to park. Register unmet demand once (on the first park) so the pool
		// spawns toward it.
		if !registered {
			registered = true
			s.pool.RegisterUnmetDemand()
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

// ensureWorker is the Accepted engine's unmet-demand hook: it is fired when fresh
// admission work accumulates with no parked worker (queueFresh batch) or when a
// flush is accepted from outside a drive (forced, or drained by the timer). It
// brings up a scheduler if none is around to drain that work — otherwise a flush
// coming due after the pool has scaled to zero would never run. This
// Accepted-internal demand is fire-and-forget (not counter-balanced like the
// incoming Handoff's Post demand), so it routes to [execpool.Pool.Nudge].
func (s *Scheduler[N]) ensureWorker() { s.pool.Nudge() }

// ── Scheduled / timed work (flush deadlines) ─────────────────────────────────

// Reschedule ensures w is scheduled to be accepted at at, returning whether
// it did so (false if w was already drained or claimed, meaning a flush for
// it is already in flight). A never-scheduled w is inserted; an already
// scheduled one has its time replaced. See [delayq.Queue.Reschedule]: a
// caller holding its own per-item lock learns, atomically with the queue
// state, whether w is still schedulable.
func (s *Scheduler[N]) Reschedule(w ScheduledWork[N], at time.Time) bool {
	return s.scheduled.Reschedule(w, at)
}

// ClaimForFlush arbitrates whether the caller may flush w out-of-band,
// returning true if so (false if w was already drained, i.e. a deadline-driven
// execution already claimed it). It removes any pending scheduled entry for w
// when granting the claim. See [delayq.Queue.ClaimForFlush].
func (s *Scheduler[N]) ClaimForFlush(w ScheduledWork[N]) bool {
	return s.scheduled.ClaimForFlush(w)
}

// ForceFresh accepts w now, ahead of any deadline, and fires demand (spawning
// a worker if none is idle). It does not consult the scheduled queue, so it
// works for work that was never scheduled — e.g. a no-deadline funnel instance
// the end-of-work sweep flushes. The caller is responsible for any arbitration
// (the funnel sweep gates each push behind ClaimForFlush).
func (s *Scheduler[N]) ForceFresh(w Work[N]) { s.accepted.Accept(w) }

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
		Census.SupplySchedTimer.Add(1)
		s.accepted.Accept(w)
	}
	s.armTimer()
}

// ── Synchronous dispatch (a body running sub-work inline) ─────────────────────

// ExecuteNowOrQueue runs w synchronously on the caller's goroutine, or — if it
// postpones — parks it on the Accepted postponed queue for a scheduler to retry.
func (s *Scheduler[N]) ExecuteNowOrQueue(ctx context.Context, ex Execution[N], w Work[N]) error {
	return s.accepted.ExecuteNowOrQueue(ctx, ex, w)
}

// ── Consumer side: the scheduler worker (an execpool.Worker) ──────────────────

// schedulerWorker drives the Accepted engine on behalf of one pool goroutine. The
// execpool.Pool runs `for { Wait; Work } ; Close`; the scheduler does all its work in
// Wait (one ExecuteOne) and leaves Work empty, because admission + the body handoff
// both happen inside ExecuteOne's work.Execute.
type schedulerWorker[N Notification] struct {
	sched *Scheduler[N]

	// pullFn is the bound pull (the AddWorkFunc ExecuteOne calls), cached to avoid a
	// per-Wait closure alloc.
	pullFn AddWorkFunc[N]

	// per-Wait scratch (set in Wait, read in pull/selectWork):
	idleCh <-chan time.Time
	woken  bool  // workWaitCh fired: fresh/postponed work may be ready
	wake   N     // the wake workWaitCh delivered, for the controller to settle
	exit   bool  // idle/stop fired: stop this worker
	selErr error // ctx cancel surfaced from the select
}

// Wait drives one ExecuteOne: it finds and executes a single admission item (fresh →
// postponed → pulled from incoming), composing execpool's idle channel for
// scale-to-zero. It returns true to continue the loop (an item was admitted) and false
// to stop (idle scale-to-zero, pool teardown, or ctx cancel). The worker's commit point
// is inside the drive — just before the first admission body runs, which may block — so
// establish rides ExecuteOne's onSecure seam.
func (w *schedulerWorker[N]) Wait(workerCtx context.Context, idle <-chan time.Time, establish func()) bool {
	w.idleCh = idle
	err := w.sched.accepted.ExecuteOne(workerCtx, w.pullFn, establish)
	return err == nil
}

// Work is a no-op: Wait's ExecuteOne already admitted the item (and handed any body to
// the executor). The execpool.Worker contract still calls it once per Wait==true.
func (w *schedulerWorker[N]) Work(context.Context) {}

// Close releases per-worker resources. The scheduler holds none beyond the pool-owned
// idle timer, so this is currently empty.
func (w *schedulerWorker[N]) Close(context.Context) {}

// pull is the AddWorkFunc ExecuteOne invokes when fresh+postponed are empty. The
// non-blocking probe (waiters == nil) is a no-op: incoming is an unbuffered Handoff
// with no TryPopFront. The blocking path registers on the Accepted waiters, then parks
// on incoming.PopFrontFunc composing the workWaitCh (fresh/postponed became ready),
// execpool's idle, and pool-teardown/ctx. Flush deadlines are NOT watched here —
// the scheduler's timer accepts a due flush, and that wakes a worker via workWaitCh.
func (w *schedulerWorker[N]) pull(
	ctx context.Context,
	queueFn QueueWorkFunc[N],
	waiters *rdvq.Waiters[N],
	confirmWaitFn func() bool,
) (N, error) {
	if waiters == nil {
		// Unbuffered Handoff: nothing to probe without blocking.
		return *new(N), nil
	}

	w.woken, w.wake, w.selErr, w.exit = false, *new(N), nil, false

	// Workers idle-exit (scale to zero) freely; a flush deadline is honored by
	// the scheduler's timer, whose Accept spawns a worker when one comes due.
	// No per-worker idle-exit suppression.
	idleCh := w.idleCh

	var newWork Work[N]
	waiters.WaitFunc(confirmWaitFn,
		func(workWaitCh <-chan N) bool {
			work, ok := w.sched.incoming.PopFrontFunc(
				func(inboxCh <-chan Work[N]) (Work[N], bool) {
					return w.selectWork(ctx, inboxCh, workWaitCh, idleCh)
				},
			)
			if ok {
				newWork = work
			}
			return w.woken
		},
	)
	if newWork != nil {
		queueFn(newWork)
	}
	if w.exit && w.selErr == nil {
		// idle scale-to-zero or pool teardown: tell ExecuteOne to stop.
		w.selErr = ErrEndOfWork
	}
	return w.wake, w.selErr
}

// selectWork is the scheduler's canonical park select. It has no outbox case
// (incoming is an outbox-free Handoff) and no deadline case (the scheduler's
// timer accepts due work, which wakes via workWaitCh).
func (w *schedulerWorker[N]) selectWork(
	ctx context.Context,
	inboxCh <-chan Work[N],
	workWaitCh <-chan N,
	idleCh <-chan time.Time,
) (Work[N], bool) {
	select {
	case work := <-inboxCh:
		return work, true
	case n := <-workWaitCh:
		// woken: fresh/postponed work may be ready; return to re-probe. The
		// wake rides up to the driving controller, which owns its settle.
		w.woken, w.wake = true, n
		return nil, false
	case <-idleCh:
		w.exit = true // idle scale-to-zero
		return nil, false
	case <-ctx.Done():
		// pool teardown (workerCtx.Done() == poolCtx) or cancel: stop this worker.
		w.exit = true
		return nil, false
	}
}
