// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package workq

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"

	"github.com/petenewcomb/streampool/internal/trace"

	"github.com/petenewcomb/streampool/internal/cerr"
	"github.com/petenewcomb/streampool/internal/nbcq"
	"github.com/petenewcomb/streampool/internal/omnipool"
	"github.com/petenewcomb/streampool/internal/rdvq"
)

// Accepted is the engine both queues of this package are built on: a queue
// of fresh work with a waiter set for the workers that find nothing to do,
// and the door through which a resource delivers an item it had refused.
// Work enters as fresh through [Accepted.Accept]. A work that a resource
// refuses does not come back: it rests at the resource, registered, with
// the queue's relay armed, and the resource's completion wake carries it
// back through the relay to a parked worker, which attempts that item and
// nothing else. A pass therefore attempts what a wake delivered, if
// anything, then fresh work in FIFO order, then parks; a wake ends the
// park. Every item is fresh, being attempted, or registered at a resource
// that owes it a delivery.
type Accepted[N Notification] struct {
	fresh nbcq.Queue[Work]

	// returned holds the fresh items that came with a wake to a worker that was
	// leaving, when no other worker was parked. They were ahead of every item
	// on fresh, so a worker takes them first: with one worker at a time, fresh
	// work starts in the order of the Accept calls.
	returned nbcq.Queue[Work]

	waiters rdvq.ShardedWaiters[N]
	relay   Relay[N]

	// carry makes a wake that carries a fresh item; it is nil for a queue
	// whose fresh work is only announced. giveFn is the give method, cached to
	// avoid closure reallocations.
	carry  func(Work) N
	giveFn func(N) N

	// spawner is the worker pool of a spawn-capable queue. Fresh work and a
	// held wake are its unmet demand, registered before the push and
	// unregistered by the worker that pops it, so the pool spawns toward
	// the item whatever becomes of the wake (a wake can land on a worker
	// that is leaving on its idle timeout, and the pool's spawn slot is
	// released only as that worker exits). Nil for a queue whose owner
	// drives its own work (the per-wave workQueue).
	spawner Spawner

	// heldWakes keeps, on a spawn-capable queue, the delivered wakes that
	// found no parked worker: each is counted demand, and the worker that
	// comes for it attempts the item it carries. Its report to the resource
	// is landed — a worker is bound to come, so the balance the wake
	// announces stays protected until the attempt.
	heldWakes nbcq.Queue[N]

	// postponed keeps, on a queue that mints no workers, the items whose
	// delivery found no parked worker. Such a queue's workers can be
	// captured for an unbounded time, so nobody is bound to come and the
	// delivery is honestly refused: the wake dies with the report, which
	// changes nothing at the resource (docs/plan/capital-movement.md, rule
	// 4), and the bare item waits here for the next pass, which attempts it
	// as the delivery's owner. Every entry is owed one attempt, so no pass
	// may skip it.
	postponed nbcq.Queue[Work]

	// readyWorkers counts, on a queue that mints no workers, the sessions
	// ([Session]) that are not executing a body; try pumps are in none.
	// Such a queue is responsive while the count is above zero.
	readyWorkers atomic.Int64

	// responsivenessWatchers holds the watchers the queue's items asked to
	// be told when the queue's responsiveness changes.
	responsivenessWatchersMu sync.Mutex
	responsivenessWatchers   map[ResponsivenessWatcher]struct{}

	// ctlPool is the per-instantiation controller pool, cached here because
	// a generic type cannot cache its pool at package scope.
	ctlPool *omnipool.Pool[controller[N]]
}

// Spawner is the worker pool a spawn-capable queue reports its demand to
// (an execpool.Pool): counted unmet demand, one unit per item a worker is
// bound to come for.
//
// A spawner never makes a delivery wait for a body to end: each unit of
// unmet demand gets a worker without any body returning first. That is
// why a queue with a spawner is always responsive; a spawner that limits
// its workers would break it. A spawn can wait for the pacer first: that
// wait has a bound, and it is not for a body.
type Spawner interface {
	RegisterUnmetDemand()
	UnregisterUnmetDemand()
}

// Init initializes the work queue. spawner is the queue's worker pool (see
// the field); pass nil for a queue that does not spawn on demand. carry, if
// not nil, makes an unconserved wake that carries a fresh item: Accept then
// gives the oldest fresh item to the worker it wakes. A queue with a spawner
// has no carry: its fresh items are counted demand, which the worker that pops
// one takes back.
//
//nolint:contextcheck // background context used only for tracing
func (q *Accepted[N]) Init(spawner Spawner, carry func(Work) N) {
	if spawner != nil && carry != nil {
		panic("workq: Accepted.Init with a spawner and a carry")
	}
	traceRegion := "workq.Accepted.Init"
	defer trace.StartRegion(context.Background(), traceRegion).End()
	trace.Logf(context.Background(), traceRegion,
		"Accepted=%p, fresh=%p, postponed=%p, waiters=%p",
		q, &q.fresh, &q.postponed, &q.waiters)

	q.fresh.Init()
	q.returned.Init()
	q.postponed.Init()
	q.waiters.Init()
	q.heldWakes.Init()
	// The queue's relay, fired by the resource that holds it as a registered
	// demand's attendant with the item on the wake. Its report never narrows
	// delivery (docs/notification-conservation.md).
	q.relay = Relay[N]{listener: rdvq.NewListener[N](q.deliver), q: q}
	q.spawner = spawner
	q.carry, q.giveFn = carry, q.give
	q.ctlPool = omnipool.For[controller[N]]()
}

// Relay is the queue's relay, for a driver outside the queue that lets a
// work register with this queue as the delivery's destination
// ([Registering]).
func (q *Accepted[N]) Relay() *Relay[N] { return &q.relay }

// Relay is a queue's relay: the attendant a work arms at a resource that
// refuses it, with the queue as the delivery's destination. It answers for
// the queue, which is the notification's target whoever armed it.
type Relay[N Notification] struct {
	listener *rdvq.Listener[N]
	q        *Accepted[N]
}

// Notify hands a resource's completion wake, carrying the item, to the
// queue, and reports whether it reached a party that will act without any
// further event.
func (r *Relay[N]) Notify(n N) bool { return r.listener.Notify(n) }

// Responsive reports whether the queue is responsive.
func (r *Relay[N]) Responsive() bool {
	q := r.q
	return q.spawner != nil || q.readyWorkers.Load() > 0
}

// WatchResponsiveness adds w to the watchers told when the queue's
// responsiveness changes, until the queue's [Accepted.Reset]. A queue that
// mints workers is always responsive, so it keeps no watchers.
func (r *Relay[N]) WatchResponsiveness(w ResponsivenessWatcher) {
	q := r.q
	if q.spawner != nil {
		return
	}
	q.responsivenessWatchersMu.Lock()
	if q.responsivenessWatchers == nil {
		q.responsivenessWatchers = make(map[ResponsivenessWatcher]struct{})
	}
	q.responsivenessWatchers[w] = struct{}{}
	q.responsivenessWatchersMu.Unlock()
}

// deliver is the queue's listener: a resource completed a registered demand
// and delivers the item on n. It hands n to a parked worker, else keeps it
// (keep), and reports whether the delivery reached a party that will act
// without any further event. A worker that received n late and leaves
// without a pass delivers it here again (WaitForNew).
func (q *Accepted[N]) deliver(n N) bool {
	if trace.IsEnabled() {
		trace.Logf(context.Background(), "workq.Accepted.deliver",
			"Accepted(%p) conserved=%v", q, n.Conserved())
	}
	if q.waiters.Notify(n) {
		return true
	}
	return q.keep(n)
}

// keep takes in a delivery no parked worker took (stash), and wakes a
// worker that parked between the miss and the push, so the pass that finds
// the entry under its registration is not deferred to the next. It settles
// nothing: a resource calls it inside its own mutex section, and a leaving
// worker settles the wake itself. Reports whether a party is bound to act
// on the delivery.
func (q *Accepted[N]) keep(n N) bool {
	landed := q.stash(n)
	q.waiters.Notify(*new(N))
	return landed
}

// stash stores a delivery for a later pass and reports whether a party is
// bound to act on it. On a spawn-capable queue the wake is held as counted
// demand and the spawned worker attempts its item: landed. On a queue that
// mints no workers the bare item is postponed and the wake is the caller's
// to settle: not landed, and the resource declines.
func (q *Accepted[N]) stash(n N) bool {
	if !n.Conserved() {
		return false
	}
	if q.spawner != nil {
		q.spawner.RegisterUnmetDemand()
		q.heldWakes.PushBack(n)
		return true
	}
	if w := n.Item(); w != nil {
		q.postponed.PushBack(w)
	}
	return false
}

// Reset returns the queue to its rest state for its single owner's next
// cycle: held wakes go back to their sources and the waiter set is checked
// to be at rest. Quiescence is the caller's contract
// — no worker parked, no wake in flight — under which the finished cycle
// must also have drained all its work (Done implies the queues are empty),
// so residue here is a framework bug and panics. The warm queues'
// never-re-Init contract is untouched: draining and the waiter-set reset
// are ordinary operations.
func (q *Accepted[N]) Reset() {
	q.responsivenessWatchersMu.Lock()
	clear(q.responsivenessWatchers) // the next cycle's items watch afresh
	q.responsivenessWatchersMu.Unlock()
	if _, ok := q.fresh.TryPopFront(); ok {
		panic("workq: Accepted.Reset with fresh work queued")
	}
	if _, ok := q.returned.TryPopFront(); ok {
		panic("workq: Accepted.Reset with returned work queued")
	}
	if _, ok := q.postponed.TryPopFront(); ok {
		panic("workq: Accepted.Reset with postponed work queued")
	}
	for {
		n, ok := q.heldWakes.TryPopFront()
		if !ok {
			break
		}
		n.Forward()
	}
	q.waiters.Reset()
}

// Accept queues w as fresh work and wakes a parked worker, with the oldest
// fresh item if the queue has a carry. It is the door
// for new work and is backpressure-neutral: w already passed whatever
// admission its owner applies. On a spawn-capable queue w is unmet demand
// on the pool, registered before it can be popped, so a worker comes for it
// whether or not the wake lands (the funnel-sweep wedge, when every worker
// is busy inside a body and none is parked).
func (q *Accepted[N]) Accept(w Work) {
	if q.spawner != nil {
		q.spawner.RegisterUnmetDemand()
	}
	q.fresh.PushBack(w)
	q.wakeForFresh()
}

// popFresh takes the oldest fresh item.
func (q *Accepted[N]) popFresh() (Work, bool) {
	if w, ok := q.returned.TryPopFront(); ok {
		return w, true
	}
	return q.fresh.TryPopFront()
}

// wakeForFresh wakes a parked worker for a push on fresh or returned.
func (q *Accepted[N]) wakeForFresh() {
	if q.carry == nil {
		q.waiters.Notify(*new(N))
		return
	}
	q.waiters.NotifyFunc(*new(N), q.giveFn)
}

// give takes the oldest fresh item for a worker that was claimed, or none if
// other workers took them all. It runs after the claim, so an item leaves the
// queue only for a worker that receives it.
func (q *Accepted[N]) give(n N) N {
	if w, ok := q.popFresh(); ok {
		return q.carry(w)
	}
	return n
}

// AddWorkFunc is the owner's select at the engine's park. The engine calls it
// once per park, after registering in its waiter set and confirming the park
// is still needed; notificationCh is that registration's channel. The
// function blocks until something ends the park and reports what did.
type AddWorkFunc[N Notification] func(ctx context.Context, notificationCh <-chan N) AddWorkResult[N]

// AddWorkResult is what ended a park. The zero value is "nothing happened":
// the engine passes again.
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

// Session is a worker's parking pump session on a queue, from Begin to
// End. The parking [Session.ExecuteOne] runs only in one. On a queue that
// mints no workers, a session counts as a ready worker while it is not
// executing a body; a session on a queue that mints workers counts nothing,
// as that queue is always responsive. The caller owns the value.
//
// A session is responsive unless it is executing a body. A session on a
// queue that mints workers tracks nothing.
type Session[N Notification] struct {
	q *Accepted[N]

	// inBody is set while the session executes a body. Attendants on other
	// goroutines read it (Responsive).
	inBody atomic.Bool

	// watcher is told when the session's responsiveness changes; at most
	// one, as one goroutine owns the session.
	watcher ResponsivenessWatcher
}

// Begin opens the session on q.
func (s *Session[N]) Begin(q *Accepted[N]) {
	s.q = q
	s.countReady()
}

// End closes the session and drops its watcher.
func (s *Session[N]) End() {
	s.uncountReady()
	s.q = nil
	s.watcher = nil
}

// Responsive reports whether the session is not executing a body. An ended
// session is responsive. Its readers are watchers' attendants, so on a
// session that tracks nothing, which no watcher can watch, it reports true.
func (s *Session[N]) Responsive() bool {
	return !s.inBody.Load()
}

// WatchResponsiveness makes w the session's watcher, told at each body edge.
// It panics on a session of a queue that mints workers, which tracks nothing.
func (s *Session[N]) WatchResponsiveness(w ResponsivenessWatcher) {
	if s.q.spawner != nil {
		panic("workq: WatchResponsiveness on a session of a queue that mints workers")
	}
	s.watcher = w
}

// bodyStarted marks the session as executing a body: it stops counting as
// a ready worker, and its watcher is told.
func (s *Session[N]) bodyStarted() {
	if s.q.spawner != nil || s.inBody.Load() {
		return
	}
	s.inBody.Store(true)
	s.uncountReady()
	if s.watcher != nil {
		s.watcher.ResponsivenessChanged()
	}
}

// bodyEnded marks the session's body as returned: it counts as a ready
// worker again, and its watcher is told.
func (s *Session[N]) bodyEnded() {
	if !s.inBody.Load() {
		return
	}
	s.inBody.Store(false)
	s.countReady()
	if s.watcher != nil {
		s.watcher.ResponsivenessChanged()
	}
}

// countReady counts the session as a ready worker of its queue.
func (s *Session[N]) countReady() {
	q := s.q
	if q.spawner == nil && q.readyWorkers.Add(1) == 1 {
		q.tellResponsivenessWatchers()
	}
}

// uncountReady stops counting the session as a ready worker of its queue.
func (s *Session[N]) uncountReady() {
	q := s.q
	if q.spawner == nil && q.readyWorkers.Add(-1) == 0 {
		q.tellResponsivenessWatchers()
	}
}

// ExecuteOne processes exactly one work item in the session: a pass
// attempts the delivered item, if any, then fresh work; if nothing starts it
// parks in addWorkFn and passes again when the park ends.
//
// Returns the error value from the work item if one was executed, the error
// addWorkFn reported, or [ErrEndOfWork] if the engine would have parked but
// addWorkFn was nil. An errored attempt frees its item.
//
// onSecure, if non-nil, fires exactly once just before the first work body
// runs — on EVERY path work reaches execution, not only the park path. A
// worker.Pool driver passes its spawn-token release here: the token must
// drop before the body runs because the body may block (a task draining a
// nested subwave, a blocking Post), and a blocking body that still pinned
// the token would starve the demand that needs another worker. A wave's
// skim passes the park bracket it opens at its first handler. nil for a
// driver that has nothing to do before the first body.
func (s *Session[N]) ExecuteOne(ctx context.Context, addWorkFn AddWorkFunc[N], onSecure Securer) error {
	q := s.q
	traceRegion := "workq.Session.ExecuteOne"
	defer trace.StartRegion(ctx, traceRegion).End()
	trace.Logf(ctx, traceRegion, "Accepted=%p", q)

	if err := ctx.Err(); err != nil {
		return err
	}

	c := newController[N](q)
	c.session = s
	c.addWorkFn = addWorkFn
	c.onSecure = onSecure
	defer c.Free()

	ending := false
	for {
		// The pass runs before any context check: a wake the park received
		// is attempted by its taker, never dropped.
		if err := c.pass(ctx); c.started || err != nil {
			return err
		}
		if ending {
			return ErrEndOfWork
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		err := c.WaitForNew(ctx)
		switch {
		case errors.Is(err, ErrEndOfWork):
			ending = true // one more pass for what arrived meanwhile
		case err != nil:
			return err
		}
	}
}

// TryExecuteOne is one pass without a park: the delivered items, then
// fresh. Returns true if a work item was executed, false if none was ready,
// and the error value from the work item if one was executed. onSecure is
// as for [Session.ExecuteOne]. A try pump is in no session.
func (q *Accepted[N]) TryExecuteOne(ctx context.Context, onSecure Securer) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}

	c := newController[N](q)
	c.onSecure = onSecure
	defer c.Free()
	err := c.pass(ctx)
	return c.started, err
}

type controller[N Notification] struct {
	q            *Accepted[N]
	session      *Session[N] // the drive's session; nil for a try pump
	started      bool        // the current attempt called Starting
	delivered    bool        // the current attempt is a delivery (Delivered)
	currentWork  Work        // the item the current attempt executes (Relay)
	addWorkFn    AddWorkFunc[N]
	onSecure     Securer // fires before the first body; see ExecuteOne
	securedFired bool    // onSecure already fired for this drive

	// notification is the wake this drive's park received, if it is a conserved
	// value or carries a fresh item. The next pass attempts its item before
	// anything else. A start consumes it; the attempt's decline forwards it,
	// after the item let go of its delivery.
	notification N

	// The park's scratch: the confirm and the select body are cached method
	// values, so the park's context and outcome ride on the controller for
	// the park's duration instead of in closures.
	shouldStillWaitFn  func() bool            // avoid closure reallocations
	parkFn             rdvq.WaitSelectFunc[N] // avoid closure reallocations
	shouldStillWaitCtx context.Context        //nolint:containedctx // temporary to avoid closure allocation
	parkResult         AddWorkResult[N]
}

// Init implements omnipool.Initer to set up self-referential closures
func (c *controller[N]) Init() {
	c.shouldStillWaitFn = c.shouldStillWait
	c.parkFn = c.park
}

// Reset implements omnipool.Resetter to clear state while preserving allocations
func (c *controller[N]) Reset() {
	// A drive ends only after the pass that attempts what its park
	// received, so no wake is held here.
	if holds(c.notification) {
		panic("workq: controller recycled holding a delivered wake")
	}
	*c = controller[N]{
		shouldStillWaitFn: c.shouldStillWaitFn,
		parkFn:            c.parkFn,
	}
}

func newController[N Notification](q *Accepted[N]) *controller[N] {
	c := q.ctlPool.Get()
	c.q = q
	return c
}

// pass attempts, in order, the wake this drive's park received, the wakes
// the queue holds for a spawned worker, the items a refused delivery left,
// and fresh work, and stops at the first start or error.
func (c *controller[N]) pass(ctx context.Context) error {
	traceRegion := "workq.controller.pass"
	defer trace.StartRegion(ctx, traceRegion).End()

	if n := c.notification; holds(n) {
		c.notification = *new(N)
		if err := c.attemptDelivered(ctx, n); c.started || err != nil {
			return err
		}
	}
	for {
		n, ok := c.q.heldWakes.TryPopFront()
		if !ok {
			break
		}
		c.q.spawner.UnregisterUnmetDemand() // this worker came for it
		if err := c.attemptDelivered(ctx, n); c.started || err != nil {
			return err
		}
	}
	for {
		w, ok := c.q.postponed.TryPopFront()
		if !ok {
			break
		}
		if err := c.attempt(ctx, w, true, *new(N)); c.started || err != nil {
			return err
		}
	}
	for {
		w, ok := c.q.popFresh()
		if !ok {
			break
		}
		if c.q.spawner != nil {
			c.q.spawner.UnregisterUnmetDemand() // this worker took the fresh item
		}
		if err := c.attempt(ctx, w, false, *new(N)); c.started || err != nil {
			return err
		}
	}
	return nil
}

// holds reports whether n is more than an announcement: it is owed a settle, or
// carries a fresh item.
func holds[N Notification](n N) bool { return n.Conserved() || n.Item() != nil }

// attemptDelivered attempts the item n carries: as a delivery if n is
// conserved, else as fresh work. A wake that carries none has nothing to
// attempt and is forwarded.
func (c *controller[N]) attemptDelivered(ctx context.Context, n N) error {
	w := n.Item()
	if w == nil {
		n.Forward()
		return nil
	}
	return c.attempt(ctx, w, n.Conserved(), n)
}

// attempt executes w once. delivered says the attempt is a delivery's, and
// n is the wake that delivered it (zero for a postponed item, whose wake
// died with the refusal). A start consumes n and frees w (the started work
// hands itself on, or ran to completion here and reports its own error); a
// decline forwards n, after w let go of the delivery, and leaves w resting
// at its resource; an errored attempt frees w and settles n, which the
// resource that refused w has already retired.
func (c *controller[N]) attempt(ctx context.Context, w Work, delivered bool, n N) error {
	traceRegion := "workq.controller.attempt"
	defer trace.StartRegion(ctx, traceRegion).End()
	if trace.IsEnabled() {
		trace.Logf(ctx, traceRegion, "executing %v delivered=%v", w, delivered)
	}

	if c.started {
		panic("started should not be set before execution")
	}

	// Release the driver's spawn token before running ANY body, on every path
	// work reaches here. The body may block (nested-subwave drain, blocking
	// Post), so a token still held across it would starve the demand for a
	// replacement worker. The release can wait for the pacer first: a new
	// worker spawns its successor there. Fires once per drive; the worker
	// side is itself idempotent. See ExecuteOne's onSecure.
	if c.onSecure != nil && !c.securedFired {
		c.securedFired = true
		c.onSecure.Secure()
	}

	c.currentWork, c.delivered = w, delivered
	returned := false
	defer func() {
		if !returned { // a body that ran here panicked or called runtime.Goexit
			if c.session != nil {
				c.session.bodyEnded()
			}
			w.Free()
			n.Forward()
		}
	}()
	err := w.Execute(ctx, c)
	returned = true
	if c.session != nil {
		c.session.bodyEnded()
	}
	c.currentWork, c.delivered = nil, false

	switch {
	case c.started:
		w.Free()
	case err != nil:
		trace.Logf(ctx, traceRegion, "%v returned err=%v", w, err)
		w.Free()
		n.Forward()
	default:
		trace.Logf(ctx, traceRegion, "%v rests at its resource", w)
		n.Forward()
	}

	if errors.Is(err, ErrEndOfWork) {
		panic("ErrEndOfWork received from work function")
	}
	return err
}

// park is the select body of the engine's registration: the owner's
// AddWorkFunc, with its result kept for WaitForNew.
func (c *controller[N]) park(notificationCh <-chan N) (N, bool) {
	c.parkResult = c.addWorkFn(c.shouldStillWaitCtx, notificationCh)
	return c.parkResult.notification, c.parkResult.notified
}

// WaitForNew registers in the queue's waiter set, confirms the park is still
// needed (shouldStillWait), and parks in addWorkFn. A received conserved
// wake — through the park, or late, as the worker withdrew — becomes the
// drive's held notification, for the pass that follows. A park that ended in
// an error other than [ErrEndOfWork] ends the drive with no further pass, so
// a wake received with it goes back through the queue's delivery (deliver),
// as its resource's delivery would: to another parked worker, else kept as
// a miss is, and a delivery that does not land is forwarded. A valueless
// wake received with it announced fresh work this worker will not attempt,
// so it goes to another parked worker; if none is parked, the work is found
// by the next pass or park. A fresh item that came with the wake goes the same
// way, and back to the queue (returned) if no worker is parked.
func (c *controller[N]) WaitForNew(ctx context.Context) error {
	traceRegion := "workq.controller.WaitForNew"
	defer trace.StartRegion(ctx, traceRegion).End()
	if c.addWorkFn == nil {
		trace.Logf(ctx, traceRegion, "returning err=ErrEndOfWork")
		return ErrEndOfWork
	}

	c.shouldStillWaitCtx = ctx
	c.parkResult = AddWorkResult[N]{}
	defer func() {
		c.shouldStillWaitCtx = nil
		c.parkResult = AddWorkResult[N]{}
	}()

	n, received := c.q.waiters.WaitFunc(c.shouldStillWaitFn, c.parkFn)
	r := &c.parkResult
	if received {
		leaving := r.err != nil && !errors.Is(r.err, ErrEndOfWork)
		switch {
		case leaving && n.Conserved():
			if !c.q.deliver(n) { //nolint:contextcheck // background context used only for tracing
				n.Forward()
			}
		case leaving:
			if !c.q.waiters.Notify(n) && n.Item() != nil {
				c.q.returned.PushBack(n.Item())
				c.q.wakeForFresh() // a worker may have parked before the push
			}
		case holds(n):
			c.notification = n
		}
	}
	if trace.IsEnabled() {
		trace.Logf(ctx, traceRegion, "returning notified=%v err=%v", r.notified, r.err)
	}
	return r.err
}

// shouldStillWait is the park's confirm, run under the worker's
// registration so an arrival between the pass and the registration cannot
// be missed: the park is declined if anything waits to be attempted, and
// the next pass attempts it outside the registration. Nothing starts under
// a registration, so a landed wake always promises an attempt the worker
// can make.
func (c *controller[N]) shouldStillWait() bool {
	return c.q.fresh.Empty() && c.q.returned.Empty() && c.q.postponed.Empty() && c.q.heldWakes.Empty()
}

// Starting implements [Execution]: the body runs.
func (c *controller[N]) Starting() {
	if trace.IsEnabled() {
		trace.Logf(context.Background(), "workq.controller.Starting", "%v started", c.currentWork)
	}
	c.started = true
	if c.session != nil {
		c.session.bodyStarted()
	}
}

func (c *controller[N]) Started() bool   { return c.started }
func (c *controller[N]) MayBlock() bool  { return false }
func (c *controller[N]) Delivered() bool { return c.delivered }

// Relay is the driving queue's relay and the item it is driving, for the
// attendant a work arms before the final re-check of a miss: the attendant
// carries the item on the wake it relays. Outside [Execution] because the
// relay is typed on the queue's wake; a work asserts the execution for it,
// and an execution without it permits no registering.
func (c *controller[N]) Relay() (*Relay[N], Work) { return &c.q.relay, c.currentWork }

func (c *controller[N]) Free() {
	c.q.ctlPool.Release(c)
}

// ResponsivenessWatcher is told when a queue's responsiveness changes. A
// queue is responsive when a notification it receives is guaranteed to
// reach a worker without waiting for a body to end: a queue that mints
// workers always is; any other queue is while it has ready workers.
type ResponsivenessWatcher interface {
	ResponsivenessChanged()
}

// tellResponsivenessWatchers tells every watcher that the queue's
// responsiveness changed.
func (q *Accepted[N]) tellResponsivenessWatchers() {
	q.responsivenessWatchersMu.Lock()
	ws := make([]ResponsivenessWatcher, 0, len(q.responsivenessWatchers))
	for w := range q.responsivenessWatchers {
		ws = append(ws, w)
	}
	q.responsivenessWatchersMu.Unlock()
	for _, w := range ws {
		w.ResponsivenessChanged()
	}
}
