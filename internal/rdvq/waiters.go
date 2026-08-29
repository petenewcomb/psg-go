// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package rdvq

import (
	"context"

	"github.com/petenewcomb/streampool/internal/trace"
)

// WaitSelectFunc handles the select operation for a Waiters wait. It receives
// the wait channel and returns whether it received a wake from it (false if it
// took some other case, e.g. ctx.Done). A received [Notification] is the
// caller's to settle (used-or-forwarded). The Waiters caller handles the inbox
// bookkeeping; the user does not need to.
type WaitSelectFunc = func(waitCh <-chan Notification) bool

// BasicWaitSelect provides a standard implementation of [WaitSelectFunc] that
// selects on the wait channel and ctx.Done(). Returns whether a wake was
// received and a non-nil error if the context was cancelled instead. The
// received wake is consumed by the caller's own post-wake re-check (the
// sets this select serves carry valueless wakes announcing durable state).
func BasicWaitSelect(ctx context.Context, waitCh <-chan Notification) (bool, error) {
	traceRegion := "rdvq.BasicWaitSelect"
	trace.Logf(ctx, traceRegion, "entering select: waitCh=%p", waitCh)
	select {
	case <-waitCh:
		trace.Logf(ctx, traceRegion, "received wake from waitCh=%p", waitCh)
		return true, nil
	case <-ctx.Done():
		trace.Logf(ctx, traceRegion, "received context done signal")
		return false, ctx.Err()
	}
}

// Waiters provides a blocking wait and wake system for coordinating between
// goroutines. It can be used anywhere a multi-party blocking wait mechanism is
// needed.
//
// Waiters uses FIFO selection to ensure fairness - the waiter that has been
// waiting longest gets woken first.
//
// When goroutines register to wait, they provide a verification function that
// re-checks conditions after registration but before blocking, preventing
// missed wakes due to race conditions.
//
// A notification that finds no parked waiter is a miss, reported to the
// caller and otherwise dropped: the set keeps nothing. This is sound because
// every parker's confirmFn re-derives, after registration, the state a wake
// announces — buffered values, a registered inbox, a work queue's own
// record of what it holds — so no parked party ever needed the dropped
// wake, and a caller whose wake carries a fact that lives nowhere else
// answers for it itself (a work queue holds such a wake for its next sweep).
type Waiters struct {
	q inboxQueueQueue[Notification]
}

// Init initializes the Waiters for use. Must be called before any other operations.
//
//nolint:contextcheck // background context used only for tracing
func (w *Waiters) Init() {
	traceRegion := "rdvq.Waiters.Init"
	defer trace.StartRegion(context.Background(), traceRegion).End()
	w.q.Init()
}

// forwardWake is the orphan handler for the wake queue: a wake landing in an
// abandoned registration is forwarded — the abandoner is running and re-checks
// its own condition, but the wake's source is owed its resumption. Runs on the
// reclaiming owner's goroutine with no lock held; a no-op for valueless wakes.
func forwardWake(n Notification) { n.Forward() }

// WaitFunc registers a waiter and handles the blocking wait with custom
// select handling.
//
// Parameters:
//   - confirmFn: Function called to verify conditions after registration but
//     before blocking. The confirmFn prevents missed wakes by re-checking
//     conditions after the waiter is registered. If it returns false, the wait
//     is aborted (selectFn is not called).
//   - selectFn: Custom select function for handling the wait operation
//
// Returns whether a wake was received (false if the wait was aborted by
// confirmFn or selectFn picked some other case such as ctx.Done).
//
//nolint:contextcheck // background context used only for tracing
func (w *Waiters) WaitFunc(confirmFn func() bool, selectFn WaitSelectFunc) bool {
	traceRegion := "rdvq.Waiters.WaitFunc"
	defer trace.StartRegion(context.Background(), traceRegion).End()
	trace.Logf(context.Background(), traceRegion, "Waiters=%p", w)

	if w == nil {
		// No waiters infrastructure to register against; let selectFn run
		// against a nil channel (its non-channel cases — ctx.Done, etc. —
		// can still fire).
		return selectFn(nil)
	}

	waitInbox := w.q.borrowInbox()
	// PopFrontFunc always leaves the inbox free (received, abandoned, or orphan-drained),
	// so the owning receiver always reclaims it — recycling abandoned inboxes too (the
	// generation-stamped protocol makes the lingering hint inert).
	defer w.q.reclaimInbox(waitInbox)
	received := false
	w.q.PopFrontFunc(
		waitInbox,
		forwardWake,
		func(ib *inbox[Notification]) {
			if !confirmFn() {
				return // declined: no park
			}
			received = selectFn(ib.channel())
			if received {
				ib.emptied()
			}
		},
	)
	return received
}

// Wait registers a waiter and blocks until woken or context cancelled.
func (w *Waiters) Wait(ctx context.Context, confirmFn func() bool) error {
	var err error
	w.WaitFunc(confirmFn, func(waitCh <-chan Notification) bool {
		var received bool
		received, err = BasicWaitSelect(ctx, waitCh)
		return received
	})
	return err
}

// Notify wakes one waiting goroutine with n and reports whether a parked
// waiter took it — n is then that party's to settle. On a miss it reports
// false and n dies with the report: the caller still holds the state the
// wake announced and answers for it (a source's walk is live inside its own
// mutex section, so no forward may run here; a work queue keeps the wake
// for its next sweep). This is both the queue relay (a listener's wake-one-
// worker action) and the work-supply wake.
//
//nolint:contextcheck // background context used only for tracing
func (w *Waiters) Notify(n Notification) bool {
	return w.wakeOne(n)
}

// Reset returns the waiter set to its rest state: leftover registration
// hints are discarded. It is for single-owner lifecycle points that are
// quiescent by construction (a pooled owner's per-cycle reset): with no
// waiter registered, every remaining hint is stale — residue of abandoned
// registrations beyond reapStale's bounded budget.
func (w *Waiters) Reset() {
	w.q.drainHints()
}

// wakeOne pushes a wake to a parked waiter, returning whether one took it.
//
//nolint:contextcheck // background context used only for tracing
func (w *Waiters) wakeOne(n Notification) bool {
	traceRegion := "rdvq.Waiters.wakeOne"
	defer trace.StartRegion(context.Background(), traceRegion).End()
	trace.Logf(context.Background(), traceRegion, "Waiters=%p", w)

	return w.q.TryPushBack(n)
}

// NotifyAll wakes all waiting goroutines to re-check for work. A broadcast
// carries no source: every recipient re-derives the announced state itself.
//
//nolint:contextcheck // background context used only for tracing
func (w *Waiters) NotifyAll() {
	traceRegion := "rdvq.Waiters.NotifyAll"
	defer trace.StartRegion(context.Background(), traceRegion).End()
	trace.Logf(context.Background(), traceRegion, "Waiters=%p", w)

	for w.q.TryPushBack(Notification{}) {
		// Keep waking until no parked waiter remains
	}
}
