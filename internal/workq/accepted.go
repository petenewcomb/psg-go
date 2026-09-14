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

// Accepted is the engine both queues of this package are built on: a pump
// over two queues of work, fresh (never attempted here) and postponed
// (attempted and waiting), with a waiter set for the workers that find
// nothing to do. Work enters through two doors, [Accepted.Accept] from any
// owner and postpone from the [Scheduler]; a wave's queue is an Accepted as
// it stands and has no postpone door. A pass (a controller drive) retries
// postponed work first — unless the queue stands proven idle, no event
// since could have made any of it runnable — then starts fresh work, and
// parks only after both are exhausted; a wake ends the park and the pass
// runs again. Ordering within each queue is FIFO.
type Accepted[N Notification] struct {
	fresh     nbcq.Queue[Work]
	postponed nbcq.Queue[Work]
	waiters   rdvq.Waiters[N]
	listener  *rdvq.Listener[N]

	// spawner is the worker pool of a spawn-capable queue. Fresh work is its
	// unmet demand, registered before the push and unregistered by the
	// worker that pops it, so the pool spawns toward a fresh item whatever
	// becomes of the wake (a wake can land on a worker that is leaving on
	// its idle timeout, and the pool's spawn slot is released only as that
	// worker exits). A postponed push and a missed relay nudge instead:
	// their demand is the attendance of a pass, which no pop balances. Nil
	// for a queue whose owner drives its own work (the per-wave workQueue).
	spawner Spawner

	// heldWakes keeps the conserved wakes that found no parked worker on a
	// spawn-capable queue — a relayed completion whose spawnee is bound to
	// come and take it. Each is a settle somebody owes: the next driver's
	// retry sweep is the attempt it announced, and that sweep's confirm
	// forwards it after (shouldStillWait). A queue that mints no workers
	// never holds a wake: its misses die with the false report, and the
	// source's verdict (a decline) keeps the responsibility.
	heldWakes nbcq.Queue[N]

	// epoch counts the events that can make postponed work runnable: a
	// relayed wake (a gating resource's state moved), a postpone from
	// outside a drive, and a release that returns work the pass did not
	// prove idle (releaseBuffer). A fresh acceptance is not one — fresh
	// work is always attempted. A sweep holds items out of the postponed
	// queue, where no other worker can attempt them, so an event during
	// the sweep may reach nobody able to act: the wake goes to a parked
	// peer whose retry finds nothing, or is held while the sweeper's own
	// attempts all predate it. The sweeper reads the epoch before it pops
	// its first item and compares at park-commit (shouldStillWait); a
	// change means an event arrived during the sweep, and the sweeper
	// sweeps again instead of parking.
	epoch atomic.Uint64

	// idleEpoch is the highest epoch at which a sweep attempted every
	// postponed item and none could start; zero is no proof yet (the
	// epoch counts from one). While the epoch still stands there, no event
	// has happened that could make a postponed item runnable, so a pass
	// skips the postponed queue and attempts only fresh work. The gate
	// rests on the epoch counting every such event: a postponed item is
	// enabled only by a registration whose firing is relayed to this
	// queue.
	idleEpoch atomic.Uint64

	// ctlPool is the per-instantiation controller pool, cached here because
	// a generic type cannot cache its pool at package scope.
	ctlPool *omnipool.Pool[controller[N]]
}

// Spawner is the worker pool a spawn-capable queue reports its demand to
// (an execpool.Pool): counted unmet demand for fresh work, a nudge for a
// push or relay no pop balances.
type Spawner interface {
	RegisterUnmetDemand()
	UnregisterUnmetDemand()
	Nudge()
}

// Init initializes the work queue. spawner is the queue's worker pool (see
// the field); pass nil for a queue that does not spawn on demand.
//
//nolint:contextcheck // background context used only for tracing
func (q *Accepted[N]) Init(spawner Spawner) {
	traceRegion := "workq.Accepted.Init"
	defer trace.StartRegion(context.Background(), traceRegion).End()
	trace.Logf(context.Background(), traceRegion,
		"Accepted=%p, fresh=%p, postponed=%p, waiters=%p, listener=%p",
		q, &q.fresh, &q.postponed, &q.waiters, q.listener)

	q.fresh.Init()
	q.postponed.Init()
	q.waiters.Init()
	q.epoch.Store(1)
	// The queue's relay: wake one parked worker to run a retry sweep, or —
	// with none parked — hold the wake for the next sweep and spawn a worker
	// on a spawn-capable queue (the relayed fact was consumed one-shot at
	// its source and lives nowhere else). Fired by the resource that holds
	// it as a registered demand's attendant; its outcome never narrows
	// delivery (docs/notification-conservation.md).
	q.listener = rdvq.NewListener[N](q.relay)
	q.spawner = spawner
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
	if trace.IsEnabled() {
		trace.Logf(context.Background(), "workq.Accepted.wakeOrSpawn",
			"Accepted(%p) conserved=%v", q, n.Conserved())
	}
	if q.waiters.Notify(n) {
		return true
	}
	if q.spawner == nil {
		// A queue that mints no workers keeps no copy: no driver is bound
		// to come, and the false report leaves responsibility with the
		// source, whose verdict is the decline. The epoch, bumped by the
		// relay, covers a driver already mid-sweep.
		return false
	}
	if n.Conserved() {
		q.heldWakes.PushBack(n)
	}
	q.spawner.Nudge()
	return true
}

// relay is the queue's listener: a gating resource's state moved, which
// may make postponed work runnable, so the epoch is bumped before the wake
// is offered.
func (q *Accepted[N]) relay(n N) bool {
	q.bumpEpoch("relay")
	return q.wakeOrSpawn(n)
}

// bumpEpoch records an event that can make postponed work runnable. It
// precedes the wake the event offers, so a sweeper that misses the wake
// still sees the epoch move.
func (q *Accepted[N]) bumpEpoch(event string) {
	epoch := q.epoch.Add(1)
	if trace.IsEnabled() {
		trace.Logf(context.Background(), "workq.Accepted.bumpEpoch",
			"Accepted(%p) epoch=%d event=%s", q, epoch, event)
	}
}

// markIdle records that a sweep begun at epoch attempted every postponed
// item and none could start. The record only advances: a later sweep's
// proof stands over an earlier one's.
func (q *Accepted[N]) markIdle(epoch uint64) {
	for {
		idle := q.idleEpoch.Load()
		if idle >= epoch || q.idleEpoch.CompareAndSwap(idle, epoch) {
			return
		}
	}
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

// Accept queues w as fresh work and wakes a parked worker. It is the door
// for work accepted outside a drive (a flush the scheduler forces or a
// deadline makes due) and is backpressure-neutral: w already passed
// whatever admission its owner applies. On a spawn-capable queue w is
// unmet demand on the pool, registered before it can be popped, so a
// worker comes for it whether or not the wake lands (the funnel-sweep
// wedge, when every worker is busy inside a body and none is parked). The
// epoch does not move: fresh work is attempted by every pass, and a pass
// that finds it after the sweep finds it under its registration (the
// park's confirm).
func (q *Accepted[N]) Accept(w Work) {
	if q.spawner != nil {
		q.spawner.RegisterUnmetDemand()
	}
	q.fresh.PushBack(w)
	q.waiters.Notify(*new(N))
}

// postpone queues w as postponed work — attempted elsewhere and waiting —
// and wakes a parked worker, or spawns one on a spawn-capable queue. The
// pass retries postponed work before it starts any fresh work, so w is
// retried ahead of every later acceptance. For pushes outside a drive; the
// [Scheduler] is its only owner, so a wave's queue keeps no postpone door.
func (q *Accepted[N]) postpone(w Work) {
	q.postponed.PushBack(w)
	q.bumpEpoch("postpone")
	q.wakeOrSpawn(*new(N))
}

// AddWorkFunc is the owner's select at the engine's park. The engine calls it
// once per park, after registering in its waiter set and confirming the park
// is still needed; notificationCh is that registration's channel. The
// function blocks until something ends the park and reports what did.
type AddWorkFunc[N Notification] func(ctx context.Context, notificationCh <-chan N) AddWorkResult[N]

// AddWorkResult is what ended a park. The zero value is "nothing happened":
// the engine sweeps again.
type AddWorkResult[N Notification] struct {
	notified     bool
	notification N
	err          error
}

// Notified reports that notificationCh delivered n. The notification is the
// engine's to settle (see [Notification]); the zero value is a valueless
// wake, so a receive is reported even when n is zero.
func (r *AddWorkResult[N]) Notified(n N) { r.notified, r.notification = true, n }

// Failed reports that the park ended in err, which ends the drive.
func (r *AddWorkResult[N]) Failed(err error) { r.err = err }

// Signals the end of work
const ErrEndOfWork = cerr.Error("end of work")

// ExecuteOne processes exactly one work item. It tries postponed work first
// (exhausting that queue), then fresh work (exhausting that queue); if nothing
// starts it parks in addWorkFn and sweeps again when the park ends. Every
// park is preceded by a full retry of the postponed queue (see the
// [Accepted] type comment).
//
// Returns the error value from the work item if one was executed, the error
// addWorkFn reported, or [ErrEndOfWork] if the engine would have parked but
// addWorkFn was nil.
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

// TryExecuteOne is one pass without a park: postponed work first, then
// fresh. Returns true if a work item was executed, false if none was ready,
// and the error value from the work item if one was executed.
func (q *Accepted[N]) TryExecuteOne(ctx context.Context) (bool, error) {
	err := ctx.Err()
	if err != nil {
		return false, err
	}

	c := newController[N](q)
	defer c.Free()

	c.beginPass()
	err = c.TryAccepted(ctx, false)
	if c.started || err != nil {
		return c.started, err
	}
	// The pass is over and nothing started: every item it held goes back
	// to whoever sweeps next, and if no event arrived meanwhile the
	// postponed queue stands proven idle at this epoch.
	c.releaseBuffer()
	if c.q.epoch.Load() == c.epoch {
		c.proveIdle()
	}
	return false, nil
}

type controller[N Notification] struct {
	q                   *Accepted[N]
	started             bool // the current attempt called Starting
	sweepPostponed      bool // the current pass attempts postponed work (beginPass)
	resweep             bool // the drive owes a postponed sweep; set by a declined park, cleared by a proof, paid at Reset
	probing             bool // the current pass is the park's confirm: attempts report Ready instead of starting
	ready               bool // an attempt of this confirm reported Ready
	buffer              []bufferedWork
	currentIndex        int
	currentWasPostponed bool
	othersReleased      bool
	addWorkFn           AddWorkFunc[N]
	onSecure            func() // released the driver's spawn token before the first body; see ExecuteOne
	securedFired        bool   // onSecure already fired for this drive
	workWasPostponed    bool
	endOfWorkErr        error

	// notification is the wake this drive's park received, held across the
	// retry sweep that follows it: a conserved value that carries the item
	// its source enabled, settled by that item's attempt. The
	// announced work's start consumes it; the announced work's postpone
	// forwards it at once (execute); any other work's start forwards it
	// before the body runs (starting), so no body captures it; a sweep that
	// ends back at a park forwards it after requeueing (shouldStillWait);
	// and the drive's teardown forwards whatever is still held (Reset) — so
	// no landed wake dies with the drive.
	notification N

	// epoch is the queue's event epoch as read at the start of this
	// pass, before its first item was popped; see [Accepted.epoch].
	epoch uint64

	// currentWork is the item the current attempt executes, and
	// currentAnnounced whether the held wake announces it ([Carrier]) —
	// taken before the attempt, because a started work may hand itself off
	// (a posted task) and be freed by its executor while this goroutine is
	// still returning, so querying the work afterwards races its recycle.
	currentWork      Work
	currentAnnounced bool

	// The park's scratch: the confirm and the select body are cached method
	// values, so the park's context and outcome ride on the controller for
	// the park's duration instead of in closures.
	shouldStillWaitFn  func() bool            // avoid closure reallocations
	parkFn             rdvq.WaitSelectFunc[N] // avoid closure reallocations
	shouldStillWaitCtx context.Context        //nolint:containedctx // temporary to avoid closure allocation
	shouldStillWaitErr error
	parkResult         AddWorkResult[N]
}

// Init implements omnipool.Initer to set up self-referential closures
func (c *controller[N]) Init() {
	c.shouldStillWaitFn = c.shouldStillWait
	c.parkFn = c.park
}

// Reset implements omnipool.Resetter to clear state while preserving allocations
func (c *controller[N]) Reset() {
	c.started = false

	// Reset internal state before returning to pool
	c.ResetForRetry()

	// The drive is over (an item started, an error, or end of work): forward
	// whatever wake is still held — its announced attempt is not coming from
	// this drive — and pay any sweep still owed as an announcement, since
	// the pass that would have proven the queue idle is not coming either.
	c.notification.Forward()
	if c.resweep {
		c.q.bumpEpoch("debt")
	}

	// Clear all but reusable allocations
	*c = controller[N]{
		buffer:            c.buffer[:0],
		shouldStillWaitFn: c.shouldStillWaitFn,
		parkFn:            c.parkFn,
	}
}

func newController[N Notification](q *Accepted[N]) *controller[N] {
	c := q.ctlPool.Get()
	c.q = q
	return c
}

// beginPass reads the queue's epoch for the pass and decides whether the
// pass sweeps postponed work: if an event has happened since the queue was
// proven idle ([Accepted.idleEpoch]), or if this drive owes the sweep
// (resweep) — a peer's proof may stand at the event's epoch, written while
// this drive held the items the event was for. The debt stands until a
// pass of this drive proves the queue idle (proveIdle): a pass that starts
// work first has not attempted everything it owes.
func (c *controller[N]) beginPass() {
	c.epoch = c.q.epoch.Load()
	c.sweepPostponed = c.resweep || c.q.idleEpoch.Load() != c.epoch
}

// proveIdle records the pass's proof — every postponed item attempted,
// none started, no event since the pass began — and clears any sweep the
// drive owed.
func (c *controller[N]) proveIdle() {
	c.q.markIdle(c.epoch)
	c.resweep = false
}

func (c *controller[N]) ExecuteOne(ctx context.Context) (bool, error) {
	c.beginPass()

	var err error
	if err := c.TryAccepted(ctx, false); c.started || err != nil {
		return c.started, err
	}

	if !c.workWasPostponed && c.endOfWorkErr != nil {
		return false, c.endOfWorkErr
	}

	// Park until work becomes available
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
// postponed claim behind it. A pass begun with the queue proven idle skips
// the postponed queue (sweepPostponed). probe is the park's confirm:
// attempts report readiness instead of starting, and the first Ready ends
// the pass.
func (c *controller[N]) TryAccepted(ctx context.Context, probe bool) error {
	traceRegion := "workq.controller.TryAccepted"
	defer trace.StartRegion(ctx, traceRegion).End()
	if trace.IsEnabled() {
		trace.Logf(ctx, traceRegion, "probe=%v sweepPostponed=%v", probe, c.sweepPostponed)
	}
	if !c.sweepPostponed {
		return c.tryAccepted(ctx, &c.q.fresh, probe)
	}
	if err := c.tryAccepted(ctx, &c.q.postponed, probe); c.started || c.ready || err != nil {
		if trace.IsEnabled() {
			trace.Logf(ctx, traceRegion, "returning workExecuted=%v ready=%v err=%v", c.started, c.ready, err)
		}
		return err
	}
	err := c.tryAccepted(ctx, &c.q.fresh, probe)
	if trace.IsEnabled() {
		trace.Logf(ctx, traceRegion, "returning workExecuted=%v ready=%v err=%v", c.started, c.ready, err)
	}
	return err
}

func (c *controller[N]) tryAccepted(ctx context.Context, q *nbcq.Queue[Work], probe bool) error {
	for c.collectAccepted(q) {
		if err := c.execute(ctx, probe); c.started || c.ready || err != nil {
			return err
		}
	}
	return nil
}

// park is the select body of the engine's registration: the owner's
// AddWorkFunc, with its result kept for WaitForNew. The report of a receive
// is the waiter set's inbox bookkeeping.
func (c *controller[N]) park(notificationCh <-chan N) bool {
	c.parkResult = c.addWorkFn(c.shouldStillWaitCtx, notificationCh)
	return c.parkResult.notified
}

// WaitForNew registers in the queue's waiter set, confirms the park is still
// needed (shouldStillWait), and parks in addWorkFn.
func (c *controller[N]) WaitForNew(ctx context.Context) error {
	traceRegion := "workq.controller.WaitForNew"
	defer trace.StartRegion(ctx, traceRegion).End()
	if c.addWorkFn == nil {
		trace.Logf(ctx, traceRegion, "returning workExecuted=false err=ErrEndOfWork")
		return ErrEndOfWork
	}

	c.shouldStillWaitCtx = ctx
	c.shouldStillWaitErr = nil
	c.parkResult = AddWorkResult[N]{}
	defer func() {
		c.shouldStillWaitCtx = nil
		c.shouldStillWaitErr = nil
		c.parkResult = AddWorkResult[N]{}
	}()

	// A conserved wake becomes the drive's held notification. The park's
	// confirm (shouldStillWait) forwards any prior-held wake before it
	// permits the park, so a received wake never lands on one still held;
	// an early confirm exit returns no wake, and the guard keeps the held
	// one for the drive's teardown to forward.
	c.q.waiters.WaitFunc(c.shouldStillWaitFn, c.parkFn)
	r := &c.parkResult
	if r.notification.Conserved() {
		c.notification = r.notification
	}
	err := r.err
	if err == nil {
		err = c.shouldStillWaitErr
	} else if c.shouldStillWaitErr != nil {
		err = errors.Join(c.shouldStillWaitErr, err)
	}

	if trace.IsEnabled() {
		trace.Logf(ctx, traceRegion, "returning workExecuted=%v err=%v", c.started, err)
	}
	return err
}

//nolint:contextcheck // background context used only for tracing
func (c *controller[N]) collectAccepted(q *nbcq.Queue[Work]) bool {
	c.currentIndex = len(c.buffer)
	work, ok := q.TryPopFront()
	if !ok {
		return false
	}
	if q == &c.q.fresh && c.q.spawner != nil {
		c.q.spawner.UnregisterUnmetDemand() // this worker took the fresh item
	}
	c.addToBuffer(work, q == &c.q.postponed)
	return true
}

func (c *controller[N]) execute(ctx context.Context, probe bool) error {
	traceRegion := "workq.Accepted.execute"
	defer trace.StartRegion(ctx, traceRegion).End()

	bw := c.buffer[c.currentIndex]
	c.currentWasPostponed = bw.wasPostponed

	if trace.IsEnabled() {
		if bw.wasPostponed {
			trace.Logf(ctx, traceRegion, "executing postponed %v at buffer index %d probe=%v", bw.work, c.currentIndex, probe)
		} else {
			trace.Logf(ctx, traceRegion, "executing fresh %v at buffer index %d probe=%v", bw.work, c.currentIndex, probe)
		}
	}

	c.probing = probe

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

	c.currentWork = bw.work
	c.currentAnnounced = c.notification.Conserved() && announces(c.notification, bw.work)
	err := bw.work.Execute(ctx, c)
	c.currentWork = nil

	if err != nil {
		trace.Logf(ctx, traceRegion, "%v returned err=%v", bw.work, err)
	}

	switch {
	case c.started:
		if probe {
			panic("workq: work started during the park's confirm")
		}
		bw.work.Free()
	case c.ready:
		// The confirm found work that would start: it is requeued with the
		// rest of the sweep and started by the next sweep, outside the
		// registration. Its wake, if this one announced it, stays held for
		// that start to settle.
		trace.Logf(ctx, traceRegion, "%v ready: the confirm ends", bw.work)
	default:
		c.workWasPostponed = true
		if c.currentAnnounced {
			// The announced attempt ran and did not convert: settle now,
			// not at the park — the sweep may start other work first.
			trace.Logf(ctx, traceRegion, "announced %v postponed: forwarding the wake", bw.work)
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
	c.releaseBuffer()
	if c.started {
		panic("Reset called after work was executed")
	}
	c.currentWasPostponed = false
	c.othersReleased = false
	c.workWasPostponed = false
	c.probing = false
	c.ready = false
}

// Blocking implements [Execution]: the body is about to block, so the rest
// of the sweep is released to the postponed queue for other workers.
func (c *controller[N]) Blocking() {
	traceRegion := "workq.controller.Blocking"
	if trace.IsEnabled() {
		if c.currentWasPostponed {
			trace.Logf(context.Background(), traceRegion, "postponed work at index %d blocking", c.currentIndex)
		} else {
			trace.Logf(context.Background(), traceRegion, "fresh work at index %d blocking", c.currentIndex)
		}
	}
	c.releaseOthers()
}

// Starting implements [Execution]: the body runs. The rest of the sweep is
// released and the held wake is settled before it does.
func (c *controller[N]) Starting() {
	traceRegion := "workq.controller.Starting"
	if c.probing {
		panic("workq: Starting called during the park's confirm")
	}
	if trace.IsEnabled() {
		if c.currentWasPostponed {
			trace.Logf(context.Background(), traceRegion, "postponed work at index %d started", c.currentIndex)
		} else {
			trace.Logf(context.Background(), traceRegion, "fresh work at index %d started", c.currentIndex)
		}
	}
	c.started = true
	c.releaseOthers()
	if c.notification.Conserved() {
		// The held wake is settled before the body runs. The announced
		// work's start is the attempt the wake asked for; any other start
		// forwards it — after the requeue, so the source's resumed
		// evaluation sees every item back in the postponed queue.
		if !c.currentAnnounced {
			c.notification.Forward()
		}
		c.notification = *new(N)
	}
}

func (c *controller[N]) Started() bool  { return c.started }
func (c *controller[N]) MayBlock() bool { return false }
func (c *controller[N]) MayStart() bool { return !c.probing }

// Relay is the driving queue's relay and the item it is driving, for the
// attendant a work arms before the final re-check of a miss: the attendant
// carries the item on the wake it relays. Outside [Execution] because the
// relay is typed on the queue's wake; a work asserts the execution for it,
// and an execution without it permits no registering.
func (c *controller[N]) Relay() (*rdvq.Listener[N], Work) { return c.q.listener, c.currentWork }
func (c *controller[N]) Announced() bool                  { return c.currentAnnounced }

// Ready implements [Execution]: the probed work would start. The confirm
// ends at the first report; the next sweep starts the work.
func (c *controller[N]) Ready() {
	if !c.probing {
		panic("workq: Ready reported outside the park's confirm")
	}
	c.ready = true
}

func (c *controller[N]) releaseOthers() {
	if !c.othersReleased {
		c.othersReleased = true
		// Make sure we don't requeue the executing item
		c.buffer[c.currentIndex].work = nil
		// Requeue the remaining work items before actually
		// executing the work function
		c.releaseBuffer()
	}
}

// shouldStillWait is the park's confirm, run under the worker's registration
// so an event between the sweep and the registration cannot be missed. It
// only confirms: the sweep's items and any fresh arrival are re-attempted as
// probes, and a work that would start reports Ready instead. A Ready report
// declines the park — the registration is abandoned, an orphan wake landing
// in it is forwarded — and the drive sweeps again, starting the work outside
// any registration. Nothing starts and nothing blocks under a registration.
func (c *controller[N]) shouldStillWait() bool {
	if c.buffer != nil {
		for c.currentIndex = range c.buffer {
			c.shouldStillWaitErr = c.execute(c.shouldStillWaitCtx, true)
			if c.ready || c.shouldStillWaitErr != nil {
				c.declinePark()
				return false
			}
		}
	}

	// Anything that accumulated before the registration.
	if c.shouldStillWaitErr = c.TryAccepted(c.shouldStillWaitCtx, true); c.ready || c.shouldStillWaitErr != nil {
		c.declinePark()
		return false
	}

	// Requeue the remaining work items before waiting. A plain requeue,
	// not a release: this sweeper stays responsible for them — an event
	// during the sweep sends it around again (below), and otherwise the
	// items are proven idle.
	c.requeueBuffer()
	// An event that arrived during this sweep may have reached no party
	// able to act on the items the sweep held: sweep again rather than
	// park, keeping the held wakes for that sweep, which is their attempt.
	if epoch := c.q.epoch.Load(); epoch != c.epoch {
		if trace.IsEnabled() {
			trace.Logf(context.Background(), "workq.controller.shouldStillWait",
				"Accepted(%p) epoch moved %d -> %d: sweeping again", c.q, c.epoch, epoch)
		}
		c.resweep = true
		return false
	}
	// No event since the pass began, and the confirm attempted everything:
	// the postponed queue is proven idle at this epoch.
	c.proveIdle()
	// The retry sweep is over and nothing postponed started: forward the
	// held wake — after the requeue, so its source's resumed evaluation
	// sees every item back in the postponed queue — and every wake the
	// queue held for this sweep (the sweep was the attempt each of them
	// announced). A wake landing from here on finds this registration.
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

// declinePark is the confirm's exit when the park is not taken: a Ready
// item is requeued and the drive owes the sweep that finds it (the item
// rests in postponed now, where only an event or the debt makes a pass
// look — and the confirm stopped at the first Ready, so a second may rest
// unprobed beside it); an error ends the drive, and the items go to
// whoever sweeps next.
func (c *controller[N]) declinePark() {
	if c.ready {
		c.requeueBuffer()
		c.resweep = true
		return
	}
	c.releaseBuffer()
}

// releaseBuffer requeues the buffer for whoever sweeps next — this drive
// is starting other work, blocking, ending, or polling — and announces
// items held across an event (the epoch moved since the pass began) by
// bumping the epoch. The event's own bump may already stand in a peer's
// idle proof — a peer that swept while this pass held the item found
// nothing — so without the announcement the item would rest behind that
// proof. A drive that goes around again itself (shouldStillWait) requeues
// without announcing and owes the sweep instead (resweep): a bump there
// would only send every peer mid-sweep around again.
func (c *controller[N]) releaseBuffer() {
	// Requeue first, then look for the event: a sweep that ran during the
	// hold found the queue without these items and may have proven it
	// idle, and only a bump after they are back makes that proof stale.
	if c.requeueBuffer() && c.q.epoch.Load() != c.epoch {
		c.q.bumpEpoch("release")
	}
}

// requeueBuffer moves all non-executed work items from the temp buffer to the
// postponed queue, then returns the buffer to the pool, and reports whether
// it moved anything. It is the sweep's postpone door; the other writer is
// [Accepted.postpone], from outside a drive.
//
//nolint:contextcheck // background context used only for tracing
func (c *controller[N]) requeueBuffer() bool {
	traceRegion := "workq.controller.requeueBuffer"
	defer trace.StartRegion(context.Background(), traceRegion).End()

	// Minimize latencies, especially tail latencies, by ensuring that collected
	// work items are sorted by ascending group and work IDs before requeuing.
	// This prioritizes older work groups and items over newer ones, preventing
	// individual items from being starved by shuffling.
	slices.SortFunc(c.buffer, func(a, b bufferedWork) int {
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
	requeued := false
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
		requeued = true
	}
	c.buffer = c.buffer[:0]
	c.currentIndex = 0
	return requeued
}

//nolint:contextcheck // background context used only for tracing
func (c *controller[N]) addToBuffer(work Work, wasPostponed bool) {
	traceRegion := "workq.controller.addToBuffer"
	c.buffer = append(c.buffer, bufferedWork{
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

type bufferedWork struct {
	work         Work
	wasPostponed bool
}
