// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package workq

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"

	"github.com/petenewcomb/streampool/internal/trace"

	"github.com/petenewcomb/streampool/internal/cerr"
	"github.com/petenewcomb/streampool/internal/nbcq"
	"github.com/petenewcomb/streampool/internal/omnipool"
	"github.com/petenewcomb/streampool/internal/rdvq"
)

// Accepted manages work items with single-item processing logic across two
// accepted-work queues, fresh and postponed. A selection pass drains fresh,
// then postponed, and only then ACCEPTS new work — so, despite appearances,
// fresh-before-postponed does not prioritize new arrivals over retries:
// postponed work is re-attempted before any new work is accepted, and the
// fresh queue can only hold work accepted after the previous postponed retry.
// A worker blocked accepting new work is
// likewise interrupted by a postponed item's readiness wake, which restarts
// the pass at the accepted queues — by the time fresh work exists, every
// pending postponed item was just attempted.
//
// The effective guarantee, and the reason for the two-queue design: work that
// could not start earlier (typically for lack of permits) is retried
// consistently ahead of accepting new work that might consume overlapping
// resources, while single-item processing and non-blocking retries preserve
// liveness. Ordering within each queue is FIFO.
type Accepted[N Notification] struct {
	fresh     nbcq.Queue[Work[N]]
	postponed nbcq.Queue[Work[N]]
	waiters   rdvq.Waiters[N]
	listener  *rdvq.Listener[N]

	// unmetDemandFn is the pool's worker-spawn signal. Fired on a wake that
	// finds no parked worker (wakeOrSpawn): when excess fresh work
	// accumulates (queueFresh), when work is accepted from outside a drive
	// (Accept), and when a relayed completion wake misses. Nil for queues
	// whose pool does not spawn on demand (e.g. the per-wave workQueue,
	// which drives its own work).
	unmetDemandFn func()

	// heldWakes keeps the conserved wakes that found no parked worker on a
	// spawn-capable queue — a relayed completion whose spawnee is bound to
	// come and take it. Each is a settle somebody owes: the next driver's
	// retry sweep is the attempt it announced, and that sweep's confirm
	// forwards it after (shouldStillWait). A queue that mints no workers
	// never holds a wake: its misses die with the false report, and the
	// source's verdict (a decline) keeps the responsibility.
	heldWakes nbcq.Queue[N]

	// epoch counts the wakes offered to this queue (wakeOrSpawn). A sweep
	// holds items out of the postponed queue, where no other worker can
	// attempt them, so an event during the sweep may reach nobody able
	// to act: the wake goes to a parked peer whose retry finds nothing, or
	// is held while the sweeper's own attempts all predate it. The sweeper
	// reads the epoch before it pops its first item and compares at
	// park-commit (shouldStillWait); a change means an event arrived
	// during the sweep, and the sweeper sweeps again instead of parking.
	epoch atomic.Uint64

	// backlog, when set, counts the work on this queue that has not yet run:
	// both fresh doors enter an item and the post-run free leaves it. Set by
	// a [Governed] owner; nil on the scheduler's queue.
	backlog *backlog[N]

	// ctlPool is the per-instantiation controller pool, cached here because
	// a generic type cannot cache its pool at package scope.
	ctlPool *omnipool.Pool[controller[N]]
}

// Init initializes the work queue. unmetDemandFn is the demand-spawn
// signal (see the field); pass nil for queues that do not spawn on
// demand.
//
//nolint:contextcheck // background context used only for tracing
func (q *Accepted[N]) Init(unmetDemandFn func()) {
	traceRegion := "workq.Accepted.Init"
	defer trace.StartRegion(context.Background(), traceRegion).End()
	trace.Logf(context.Background(), traceRegion,
		"Accepted=%p, fresh=%p, postponed=%p, waiters=%p, listener=%p",
		q, &q.fresh, &q.postponed, &q.waiters, q.listener)

	q.fresh.Init()
	q.postponed.Init()
	q.waiters.Init()
	// The queue's relay: wake one parked worker to run a retry sweep, or —
	// with none parked — hold the wake for the next sweep and spawn a worker
	// on a spawn-capable queue (the relayed fact was consumed one-shot at
	// its source and lives nowhere else). Fired by a capacity domain that
	// holds it, either as a
	// registered demand's attendant or as a planted fallback-interest
	// listener; its outcome never narrows delivery
	// (docs/notification-conservation.md).
	q.listener = rdvq.NewListener[N](q.relay)
	q.unmetDemandFn = unmetDemandFn
	q.heldWakes.Init()
	q.ctlPool = omnipool.For[controller[N]]()
}

// wakeOrSpawn wakes one parked worker with n, or — with none parked — keeps
// a conserved n for the next sweep and, on a spawn-capable queue, spawns
// the worker that will make it. It reports whether the wake reached a
// party that will act without any further event: a parked worker, or the
// spawned one (whose sweep takes the held wake). On a queue that mints no
// workers a miss is held but not landed: no driver is bound to come.
func (q *Accepted[N]) wakeOrSpawn(n N) bool {
	epoch := q.epoch.Add(1)
	trace.Logf(context.Background(), "workq.Accepted.wakeOrSpawn",
		"Accepted(%p) epoch=%d conserved=%v", q, epoch, n.Conserved())
	if q.waiters.Notify(n) {
		if n.Conserved() {
			Census.WakeDeliveredNamed.Add(1)
		} else {
			Census.WakeDeliveredNudge.Add(1)
		}
		return true
	}
	if q.unmetDemandFn == nil {
		Census.WakeMissNoCopy.Add(1)
		// A queue that mints no workers keeps no copy: no driver is bound
		// to come, and the false report leaves responsibility with the
		// source, whose verdict is the decline. The epoch, bumped above,
		// covers a driver already mid-sweep.
		return false
	}
	if n.Conserved() {
		Census.WakeHeldForSpawn.Add(1)
		q.heldWakes.PushBack(n)
	} else {
		Census.WakeSpawnNudge.Add(1)
	}
	q.unmetDemandFn()
	return true
}

func (q *Accepted[N]) relay(n N) bool {
	return q.wakeOrSpawn(n)
}

// Listener returns the queue's wake relay, for use as a registered demand's
// attendant or as a planted fallback-interest listener.
func (q *Accepted[N]) Listener() *rdvq.Listener[N] {
	return q.listener
}

// Reset returns the queue to its rest state for its single owner's next
// cycle: held wakes go back to their sources and the waiter set is reset
// (stale registration hints discarded). Quiescence is the caller's contract
// — no worker parked, no wake in flight — under which the finished cycle
// must also have drained all accepted work (Done implies the queues are
// empty), so residue here is a framework bug and panics. The warm queues'
// never-re-Init contract is untouched: draining and the waiter-set reset
// are ordinary operations.
func (q *Accepted[N]) Reset() {
	if _, ok := q.fresh.TryPopFront(); ok {
		panic("workq: Accepted.Reset with fresh work queued")
	}
	if _, ok := q.postponed.TryPopFront(); ok {
		panic("workq: Accepted.Reset with postponed work queued")
	}
	q.forwardHeldWakes()
	q.waiters.Reset()
}

// Accept queues w as fresh work and wakes a parked worker, or spawns one on
// a spawn-capable queue. It is the door for work accepted outside a drive
// (a flush the scheduler forces or a deadline makes due) and is
// backpressure-neutral: w already passed whatever admission its owner
// applies. Notify is total: it hands the wake to a parked waiter, and —
// finding no worker inbox — runs unmetDemandFn to spawn a driver rather
// than strand w in fresh (the funnel-sweep wedge, when every worker is busy
// inside a body and none is parked).
func (q *Accepted[N]) Accept(w Work[N]) {
	if q.backlog != nil {
		q.backlog.enter()
	}
	q.fresh.PushBack(w)
	Census.SupplyAccept.Add(1)
	q.wakeOrSpawn(*new(N))
}

// AddWorkFunc provides new work to the queue processor. It is called with a
// waiters set to park in when there is nothing to do. If waiters is nil,
// AddWorkFunc should not block. A queueFn is provided that should be called
// for each work item accepted. The returned [Notification] is the wake the
// park received (zero when none): the caller — the controller — owns it and
// settles it by outcome across its retry sweep (see [Notification]).
type AddWorkFunc[N Notification] func(
	ctx context.Context,
	queueFn QueueWorkFunc[N],
	waiters *rdvq.Waiters[N],
	confirmWaitFn func() bool,
) (N, error)

// QueueWorkFunc is called by AddWorkFunc to add new work items to processing.
type QueueWorkFunc[N Notification] func(Work[N])

// Signals the end of work
const ErrEndOfWork = cerr.Error("end of work")

// ExecuteOne processes exactly one work item using priority-based processing.
// It tries newly accepted work first (exhausting the queue), then postponed
// work (exhausting that queue), then new work via addWorkFn, all as non-blocking
// operations. If no immediately executable work is found, waits for new work
// or notification that a postponed work item is ready.
//
// Pass order: fresh → postponed → new work. This is not a prioritization of
// new arrivals over retries — new work is accepted only after the postponed
// queue was just exhausted, so every acceptance is immediately preceded by a
// full postponed retry (see the [Accepted] type comment).
//
// The queue's demand-spawn signal (see [Accepted.Init]) is fired when
// excess fresh work accumulates (count > 1) and no idle worker is
// available, enabling new workers to be spawned when needed.
//
// Returns the error value from the work item if one was executed, the error
// value from addWorkFn if called, or [ErrEndOfWork] if addWorkFn would have
// been called but was nil.
// onSecure, if non-nil, fires exactly once just before the first work body runs
// (see [controller.execute]) — on EVERY path work reaches execution (fresh,
// postponed-from-ExecuteNowOrQueue, or pulled-from-incoming), not only the pull
// path. A worker.Pool driver passes its spawn-token release here: the token must
// drop before the body runs because the body may block (a task draining a nested
// subwave, a blocking Post), and a blocking body that still pinned the token would
// starve the demand that needs another worker. nil for non-pool drivers (the
// funnel flusher, the wave skim/block drains) which hold no spawn token.
func (q *Accepted[N]) ExecuteOne(ctx context.Context, addWorkFn AddWorkFunc[N], onSecure func()) error {
	traceRegion := "workq.Accepted.ExecuteOne"
	defer trace.StartRegion(ctx, traceRegion).End()
	trace.Logf(ctx, traceRegion, "Accepted=%p", q)

	err := ctx.Err()
	if err != nil {
		return err
	}

	c := newController[N](q)
	c.addWorkFn = addWorkFn
	c.onSecure = onSecure
	defer c.Free()

	for {
		workExecuted, err := c.ExecuteOne(ctx)
		if workExecuted || err != nil {
			return err
		}

		err = ctx.Err()
		if err != nil {
			return err
		}

		c.ResetForRetry()
	}
}

// TryAddWorkFunc provides new work for non-blocking execution attempts.
// It should call queueFn for each available work item.
type TryAddWorkFunc[N Notification] func(context.Context, QueueWorkFunc[N]) error

// TryExecuteOne attempts to process exactly one work item using priority-based processing.
// It tries newly accepted work first (exhausting the queue), then postponed work
// (exhausting that queue), then new work via addWorkFn, all as non-blocking operations.
// If no immediately executable work is found, returns false without blocking.
//
// Pass order: fresh → postponed → new work — not a prioritization of new
// arrivals over retries; see [Accepted.ExecuteOne] and the [Accepted] type
// comment.
//
// Returns true if a work item was executed, false if no work was ready to execute.
//
// Returns the error value from the work item if one was executed, the error
// value from addWorkFn if called, or [ErrEndOfWork] if addWorkFn would have
// been called but was nil.
func (q *Accepted[N]) TryExecuteOne(ctx context.Context, addWorkFn TryAddWorkFunc[N]) (bool, error) {
	err := ctx.Err()
	if err != nil {
		return false, err
	}

	c := newController[N](q)
	c.tryAddWorkFn = addWorkFn
	defer c.Free()

	c.trigger = TrigPump
	Census.Rows[TrigPump].Sweeps.Add(1)

	// Try accepted work first
	if err := c.TryAccepted(ctx, false); c.started || err != nil {
		return c.started, err
	}

	if addWorkFn == nil {
		if c.workWasPostponed {
			return false, nil
		} else {
			return false, ErrEndOfWork
		}
	}

	// Requeue immediately because there's no need to hold buffered items to
	// recheck before waiting.
	c.requeueBuffer()

	// Try adding new work
	workAdded, addErr := c.TryAddNew(ctx)
	if !workAdded || (addErr != nil && !errors.Is(addErr, ErrEndOfWork)) {
		return false, addErr
	}

	c.workWasPostponed = false
	err = c.TryAccepted(ctx, false)
	if !c.workWasPostponed && err == nil {
		err = addErr
	}
	return c.started, err
}

type controller[N Notification] struct {
	q                   *Accepted[N]
	started             bool // the current attempt called Starting
	mayBlock            bool // the current attempt may block (a listen-capable pass)
	buffer              []bufferedWork[N]
	currentIndex        int
	currentWasPostponed bool
	othersReleased      bool
	addWorkFn           AddWorkFunc[N]
	tryAddWorkFn        TryAddWorkFunc[N]
	onSecure            func() // released the driver's spawn token before the first body; see ExecuteOne
	securedFired        bool   // onSecure already fired for this drive
	workAddedCount      int
	workWasPostponed    bool
	endOfWorkErr        error

	// notification is the wake this drive's park received, held across the
	// retry sweep that follows it: a conserved value that names the demand
	// it completed, settled by the work it announced ([Announced]). The
	// announced work's start consumes it; the announced work's postpone
	// forwards it at once (execute); any other work's start forwards it
	// before the body runs (starting), so no body captures it; a sweep that
	// ends back at a park forwards it after requeueing (shouldStillWait);
	// and the drive's teardown forwards whatever is still held (Reset) — so
	// no landed wake dies with the drive.
	notification N

	// epoch is the queue's event epoch as read at the start of this
	// sweep, before its first item was popped; see [Accepted.epoch].
	epoch uint64

	// trigger and epochAborted feed the TEMPORARY sweep census (stats.go):
	// trigger names what drove the current pass, and epochAborted marks a
	// confirm the epoch compare aborted, so the pass it forces is
	// attributed to the epoch.
	trigger      SweepTrigger
	epochAborted bool

	// currentAnnounced records, before the current work executes, whether
	// the held wake announced it ([Announced]). The answer is an address
	// identity on the work's own demand, so it cannot change across the
	// execution — and it must be taken before: a started work may hand
	// itself off (a posted task) and be freed by its executor while this
	// goroutine is still returning, so querying the work afterwards races
	// its recycle.
	currentAnnounced bool

	queueFreshFn QueueWorkFunc[N] // avoid closure reallocations

	shouldStillWaitFn  func() bool     // avoid closure reallocations
	shouldStillWaitCtx context.Context //nolint:containedctx // temporary to avoid closure allocation
	shouldStillWaitErr error
}

// Init implements omnipool.Initer to set up self-referential closures
func (c *controller[N]) Init() {
	c.queueFreshFn = c.queueFresh
	c.shouldStillWaitFn = c.shouldStillWait
}

// Reset implements omnipool.Resetter to clear state while preserving allocations
func (c *controller[N]) Reset() {
	c.started = false

	// Reset internal state before returning to pool
	c.ResetForRetry()

	// The drive is over (an item started, an error, or end of work): forward
	// whatever wake is still held — its announced attempt is not coming from
	// this drive.
	c.notification.Forward()

	// Clear all but reusable allocations
	*c = controller[N]{
		buffer:            c.buffer[:0],
		queueFreshFn:      c.queueFreshFn,
		shouldStillWaitFn: c.shouldStillWaitFn,
	}
}

func newController[N Notification](q *Accepted[N]) *controller[N] {
	c := q.ctlPool.Get()
	c.q = q
	return c
}

func (c *controller[N]) ExecuteOne(ctx context.Context) (bool, error) {
	c.epoch = c.q.epoch.Load()
	Census.Rows[c.trigger].Sweeps.Add(1)
	if c.notification.Conserved() {
		Stats.NamedSweeps.Add(1)
	} else {
		Stats.OtherSweeps.Add(1)
	}

	var err error
	if err := c.TryAccepted(ctx, false); c.started || err != nil {
		return c.started, err
	}

	if !c.workWasPostponed && c.endOfWorkErr != nil {
		return false, c.endOfWorkErr
	}

	// Avoid full blocking protocol if we can
	workAdded, err := c.TryAddNew(ctx)
	if err != nil {
		if errors.Is(err, ErrEndOfWork) {
			c.endOfWorkErr = err
			return false, nil
		}
		return false, err
	}
	if workAdded {
		c.trigger = TrigPostAdd
		return false, nil
	}

	// Block and wait for work to become available
	err = c.WaitForNew(ctx)
	if c.started {
		return true, err
	}
	if err != nil && errors.Is(err, ErrEndOfWork) {
		c.endOfWorkErr = err
		return false, nil
	}
	return false, err
}

// TryAccepted attempts to execute work from both accepted queues, postponed
// first: already-admitted work has priority over fresh, so a pass that goes
// deep into fresh work (a skim body) never strands an attempted-and-waiting
// postponed claim behind it.
func (c *controller[N]) TryAccepted(ctx context.Context, mayBlock bool) error {
	traceRegion := "workq.controller.TryAccepted"
	defer trace.StartRegion(ctx, traceRegion).End()
	trace.Logf(ctx, traceRegion, "mayBlock=%v", mayBlock)
	if err := c.tryAccepted(ctx, &c.q.postponed, mayBlock); c.started || err != nil {
		trace.Logf(ctx, traceRegion, "returning workExecuted=%v err=%v", c.started, err)
		return err
	}
	err := c.tryAccepted(ctx, &c.q.fresh, mayBlock)
	trace.Logf(ctx, traceRegion, "returning workExecuted=%v err=%v", c.started, err)
	return err
}

func (c *controller[N]) tryAccepted(ctx context.Context, q *nbcq.Queue[Work[N]], mayBlock bool) error {
	for c.collectAccepted(q) {
		if err := c.execute(ctx, mayBlock); c.started || err != nil {
			return err
		}
	}
	return nil
}

// Queue implements [Execution]: a nested dispatch's sub-work that was tried
// on the driver's goroutine and could not start lands on the postponed
// queue — it was attempted and is waiting, which is what postponed holds,
// and the pass retries postponed before it starts any fresh work. That
// order is load-bearing: the try registered the sub-work's demand without
// an attendant, and only the retry arms one. Were the miss to enter fresh
// behind other new work, a handler started from that work could park the
// driver before the demand is ever attended, leaving a reservation the pool
// reads as "owner cycling" and never lends.
//
//nolint:contextcheck // background context used only for tracing
func (c *controller[N]) Queue(work Work[N]) {
	traceRegion := "workq.controller.Queue"
	trace.Logf(context.Background(), traceRegion, "Accepted(%p) postponing tried %v", c.q, work)
	if c.q.backlog != nil {
		c.q.backlog.enter()
	}
	c.q.postponed.PushBack(work)
}

// queueFresh is the in-drive door for new work the pull added: fresh, with
// the excess-work rule — the running worker takes the first item, so demand
// is signaled only past it.
//
//nolint:contextcheck // background context used only for tracing
func (c *controller[N]) queueFresh(work Work[N]) {
	traceRegion := "workq.controller.queueFresh"
	trace.Logf(context.Background(), traceRegion, "Accepted(%p) adding fresh %v", c.q, work)
	if c.q.backlog != nil {
		c.q.backlog.enter()
	}
	c.q.fresh.PushBack(work)
	c.workAddedCount++
	if c.workAddedCount > 1 && c.q.unmetDemandFn != nil {
		Census.SupplyExcessFresh.Add(1)
		c.q.wakeOrSpawn(*new(N))
	}
}

func (c *controller[N]) TryAddNew(ctx context.Context) (bool, error) {
	traceRegion := "workq.controller.TryAddNew"
	defer trace.StartRegion(ctx, traceRegion).End()
	if c.tryAddWorkFn == nil && c.addWorkFn == nil {
		trace.Logf(ctx, traceRegion, "returning workAdded=false err=ErrEndOfWork")
		return false, ErrEndOfWork
	}

	c.workAddedCount = 0
	defer func() {
		c.workAddedCount = 0
	}()

	var err error
	if c.tryAddWorkFn != nil {
		err = c.tryAddWorkFn(ctx, c.queueFreshFn)
	} else {
		// Non-blocking probe: no park, so no wake can be received.
		_, err = c.addWorkFn(ctx, c.queueFreshFn, nil, nil)
	}
	workWasAdded := c.workAddedCount > 0
	trace.Logf(ctx, traceRegion, "returning workAdded=%v err=%v", workWasAdded, err)
	return workWasAdded, err
}

func (c *controller[N]) WaitForNew(ctx context.Context) error {
	traceRegion := "workq.controller.WaitForNew"
	defer trace.StartRegion(ctx, traceRegion).End()
	if c.addWorkFn == nil {
		trace.Logf(ctx, traceRegion, "returning workExecuted=false err=ErrEndOfWork")
		return ErrEndOfWork
	}

	c.shouldStillWaitCtx = ctx
	c.shouldStillWaitErr = nil
	defer func() {
		c.shouldStillWaitCtx = nil
		c.shouldStillWaitErr = nil
	}()

	// A conserved wake becomes the drive's held notification. The park's
	// confirm (shouldStillWait) forwards any prior-held wake before it
	// permits the park, so a received wake never lands on one still held;
	// an early confirm exit returns no wake, and the guard keeps the held
	// one for the drive's teardown to forward.
	n, err := c.addWorkFn(ctx, c.queueFreshFn, &c.q.waiters, c.shouldStillWaitFn)
	switch {
	case c.epochAborted:
		c.epochAborted = false
		c.trigger = TrigEpoch
	case n.Conserved():
		c.trigger = TrigNamedWake
	default:
		c.trigger = TrigNudge
	}
	if n.Conserved() {
		c.notification = n
	}
	if err == nil {
		err = c.shouldStillWaitErr
	} else if c.shouldStillWaitErr != nil {
		err = errors.Join(c.shouldStillWaitErr, err)
	}

	trace.Logf(ctx, traceRegion, "returning workExecuted=%v err=%v", c.started, err)
	return err
}

//nolint:contextcheck // background context used only for tracing
func (c *controller[N]) collectAccepted(q *nbcq.Queue[Work[N]]) bool {
	c.currentIndex = len(c.buffer)
	work, ok := q.TryPopFront()
	if !ok {
		return false
	}
	c.addToBuffer(work, q == &c.q.postponed)
	return true
}

func (c *controller[N]) execute(ctx context.Context, mayBlock bool) error {
	traceRegion := "workq.Accepted.execute"
	defer trace.StartRegion(ctx, traceRegion).End()

	bw := c.buffer[c.currentIndex]
	c.currentWasPostponed = bw.wasPostponed

	if trace.IsEnabled() {
		if bw.wasPostponed {
			trace.Logf(ctx, traceRegion, "executing postponed %v at buffer index %d", bw.work, c.currentIndex)
		} else {
			trace.Logf(ctx, traceRegion, "executing fresh %v at buffer index %d", bw.work, c.currentIndex)
		}
	}

	c.mayBlock = mayBlock

	if c.started {
		panic("started should not be set before execution")
	}

	// Release the driver's spawn token before running ANY body, on every path
	// work reaches here (fresh, postponed, or pulled). The body may block
	// (nested-subwave drain, blocking Post), so a token still held across it
	// would starve the demand for a replacement worker. Fires once per drive;
	// the worker side is itself idempotent. See ExecuteOne's onSecure.
	if c.onSecure != nil && !c.securedFired {
		c.securedFired = true
		c.onSecure()
	}

	if c.notification.Conserved() {
		Stats.NamedAttempts.Add(1)
	} else {
		Stats.OtherAttempts.Add(1)
	}
	row := &Census.Rows[c.trigger]
	if bw.wasPostponed {
		row.PostponedAttempts.Add(1)
	} else {
		row.FreshAttempts.Add(1)
	}
	c.currentAnnounced = c.notification.Conserved() && announcedBy(bw.work, c.notification)
	err := bw.work.Execute(ctx, c)

	if err != nil {
		trace.Logf(ctx, traceRegion, "%v returned err=%v", bw.work, err)
	}

	if c.started {
		if bw.wasPostponed {
			row.PostponedStarts.Add(1)
		} else {
			row.FreshStarts.Add(1)
		}
		bw.work.Free()
		if c.q.backlog != nil {
			c.q.backlog.leave()
		}
	} else {
		c.workWasPostponed = true
		if c.currentAnnounced {
			// The announced attempt ran and did not convert: settle now,
			// not at the park — the sweep may start other work first.
			trace.Logf(ctx, traceRegion, "announced %v postponed: forwarding the wake", bw.work)
			Stats.AnnouncedPostpones.Add(1)
			c.notification.Forward()
			c.notification = *new(N)
		}
	}

	if errors.Is(err, ErrEndOfWork) {
		panic("ErrEndOfWork received from work function")
	}

	return err
}

func (c *controller[N]) ResetForRetry() {
	c.requeueBuffer()
	if c.started {
		panic("Reset called after work was executed")
	}
	c.workAddedCount = 0
	c.currentWasPostponed = false
	c.othersReleased = false
	c.workWasPostponed = false
}

// Blocking implements [Execution]: the body is about to block, so the rest
// of the sweep is released to the postponed queue for other workers.
func (c *controller[N]) Blocking() {
	traceRegion := "workq.controller.Blocking"
	if c.currentWasPostponed {
		trace.Logf(context.Background(), traceRegion, "postponed work at index %d blocking", c.currentIndex)
	} else {
		trace.Logf(context.Background(), traceRegion, "fresh work at index %d blocking", c.currentIndex)
	}
	c.releaseOthers()
}

// Starting implements [Execution]: the body runs. The rest of the sweep is
// released and the held wake is settled before it does.
func (c *controller[N]) Starting() {
	traceRegion := "workq.controller.Starting"
	if c.currentWasPostponed {
		trace.Logf(context.Background(), traceRegion, "postponed work at index %d started", c.currentIndex)
	} else {
		trace.Logf(context.Background(), traceRegion, "fresh work at index %d started", c.currentIndex)
	}
	c.started = true
	c.releaseOthers()
	if c.notification.Conserved() {
		// The held wake is settled before the body runs. The announced
		// work's start is the attempt the wake asked for; any other start
		// forwards it — after the requeue, so the source's resumed
		// evaluation sees every item back in the postponed queue.
		if c.currentAnnounced {
			Stats.AnnouncedStarts.Add(1)
		} else {
			Stats.StrangerStarts.Add(1)
			c.notification.Forward()
		}
		c.notification = *new(N)
	}
}

func (c *controller[N]) Started() bool               { return c.started }
func (c *controller[N]) MayBlock() bool              { return c.mayBlock }
func (c *controller[N]) Listener() *rdvq.Listener[N] { return c.q.listener }

func (c *controller[N]) releaseOthers() {
	if !c.othersReleased {
		c.othersReleased = true
		// Make sure we don't requeue the executing item
		c.buffer[c.currentIndex].work = nil
		// Requeue the remaining work items before actually
		// executing the work function
		c.requeueBuffer()
	}
}

// shouldStillWait handles the race condition where work might arrive
// between our last attempt and registering as a waiter. It first checks both
// accepted queues for any new work, then retries postponed work items with
// the notification function to register for later wake-up.
func (c *controller[N]) shouldStillWait() bool {
	// Walk through the postponed work items to retry (i.e., verify that the wait
	// is still needed) and pass the notification function to them.
	if c.buffer != nil {
		// Iterate through the buffer and retry each work item while giving each
		// a chance to register for notifications
		for c.currentIndex = range c.buffer {
			c.shouldStillWaitErr = c.execute(c.shouldStillWaitCtx, true)
			if c.started || c.shouldStillWaitErr != nil {
				return false
			}
		}
	}

	// Check to make sure nothing else accumulated before we registered as a
	// waiter.
	if c.shouldStillWaitErr = c.TryAccepted(c.shouldStillWaitCtx, true); c.started || c.shouldStillWaitErr != nil {
		return false
	}

	// Requeue the remaining work items before waiting.
	c.requeueBuffer()
	// An event that arrived during this sweep may have reached no party
	// able to act on the items the sweep held: sweep again rather than
	// park, keeping the held wakes for that sweep, which is their attempt.
	if epoch := c.q.epoch.Load(); epoch != c.epoch {
		trace.Logf(context.Background(), "workq.controller.shouldStillWait",
			"Accepted(%p) epoch moved %d -> %d: sweeping again", c.q, c.epoch, epoch)
		c.epochAborted = true
		return false
	}
	// The retry sweep is over and nothing postponed started: forward the
	// held wake — after the requeue, so its source's resumed evaluation
	// sees every item back in the postponed queue — and every wake the
	// queue held for this sweep (the sweep was the attempt each of them
	// announced). A wake landing from here on finds this registration.
	if c.notification.Conserved() {
		Stats.ParkForwards.Add(1)
	}
	c.notification.Forward()
	c.notification = *new(N)
	c.q.forwardHeldWakes()
	return true
}

// forwardHeldWakes returns every wake the queue held to its source. Called
// by a sweep's confirm once the sweep — the attempt those wakes announced —
// is over, and at the queue's reset, when no sweep is coming.
func (q *Accepted[N]) forwardHeldWakes() {
	for {
		n, ok := q.heldWakes.TryPopFront()
		if !ok {
			return
		}
		n.Forward()
	}
}

// requeueBuffer moves all non-executed work items from the temp buffer to the
// postponed queue, then returns the buffer to the pool. It is the sweep's
// postpone door; the only other writer is [controller.Queue], a nested
// dispatch's miss.
//
//nolint:contextcheck // background context used only for tracing
func (c *controller[N]) requeueBuffer() {
	traceRegion := "workq.controller.requeueBuffer"
	defer trace.StartRegion(context.Background(), traceRegion).End()

	// Minimize latencies, especially tail latencies, by ensuring that collected
	// work items are sorted by ascending group and work IDs before requeuing.
	// This prioritizes older work groups and items over newer ones, preventing
	// individual items from being starved by shuffling.
	slices.SortFunc(c.buffer, func(a, b bufferedWork[N]) int {
		switch {
		case a.work == nil && b.work == nil:
			return 0
		case a.work == nil:
			return 1
		case b.work == nil:
			return -1
		case a.work.Group() < b.work.Group():
			return -1
		case a.work.Group() > b.work.Group():
			return 1
		case a.work.ID() < b.work.ID():
			return -1
		case a.work.ID() > b.work.ID():
			return 1
		default:
			panic("unexpected equal IDs in requeueBuffer")
		}
	})
	for i := range c.buffer {
		bw := &c.buffer[i]
		work := bw.work
		if work == nil {
			// All nil from here on out
			break
		}
		bw.work = nil
		trace.Logf(context.Background(), traceRegion, "pushing %v to postponed queue", work)
		c.q.postponed.PushBack(work)
	}
	c.buffer = c.buffer[:0]
	c.currentIndex = 0
}

//nolint:contextcheck // background context used only for tracing
func (c *controller[N]) addToBuffer(work Work[N], wasPostponed bool) {
	traceRegion := "workq.controller.addToBuffer"
	c.buffer = append(c.buffer, bufferedWork[N]{
		work:         work,
		wasPostponed: wasPostponed,
	})
	if trace.IsEnabled() {
		trace.Logf(context.Background(), traceRegion,
			"added %v at index %d, wasPostponed=%v", work, len(c.buffer)-1, wasPostponed)
	}
}

func (c *controller[N]) Free() {
	c.q.ctlPool.Release(c)
}

type bufferedWork[N Notification] struct {
	work         Work[N]
	wasPostponed bool
}
