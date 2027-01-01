// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package rdvq

import (
	"context"

	"github.com/petenewcomb/streampool/internal/trace"
)

// WaitSelectFunc handles the select operation for a wait. It receives the wait
// channel and returns the notification it received from it and whether it
// received one (false if it took some other case, e.g. ctx.Done). The caller
// handles the inbox bookkeeping; the user does not need to.
type WaitSelectFunc[N Notification] = func(waitCh <-chan N) (n N, received bool)

// BasicWaitSelect provides a standard implementation of [WaitSelectFunc] that
// selects on the wait channel and ctx.Done(). Returns the received
// notification, whether one was received, and a non-nil error if the context
// was cancelled instead.
func BasicWaitSelect[N Notification](ctx context.Context, waitCh <-chan N) (n N, received bool, err error) {
	traceRegion := "rdvq.BasicWaitSelect"
	trace.Logf(ctx, traceRegion, "entering select: waitCh=%p", waitCh)
	select {
	case n = <-waitCh:
		trace.Logf(ctx, traceRegion, "received wake from waitCh=%p", waitCh)
		return n, true, nil
	case <-ctx.Done():
		trace.Logf(ctx, traceRegion, "received context done signal")
		return n, false, ctx.Err()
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
// answers for it itself. A notification that lands in a registration as its
// owner withdraws it is received all the same (see [Waiters.WaitFunc]).
type Waiters[N Notification] struct {
	waiters[N, inboxList[N], inboxQueueTrait[N]]
}

// ShardedWaiters is [Waiters] without the one lock that all its parties take: the
// waiters stand in several lists, and a wake goes to the one that has waited
// longest in its list, not in the set. It is for a set where many goroutines
// register and are woken at the same time.
type ShardedWaiters[N Notification] struct {
	waiters[N, inboxStacks[N], inboxShardedQueueTrait[N]]
}

// waiters has the methods of both, over the collection C.
type waiters[N Notification, C any, CT emptyInboxesTrait[N, C]] struct {
	q inboxOnlyQueue[N, C, CT]
}

// Init initializes the Waiters for use. Must be called before any other
// operations.
//
//nolint:contextcheck // background context used only for tracing
func (w *waiters[N, C, CT]) Init() {
	traceRegion := "rdvq.Waiters.Init"
	defer trace.StartRegion(context.Background(), traceRegion).End()
	w.q.Init()
}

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
// Returns the notification the waiter received and whether it received one:
// through selectFn, or late — a notification that landed in the registration
// as the waiter withdrew it (confirmFn declined, or selectFn took another
// case). A received notification is the caller's to settle
// (used-or-forwarded).
//
//nolint:contextcheck // background context used only for tracing
func (w *waiters[N, C, CT]) WaitFunc(confirmFn func() bool, selectFn WaitSelectFunc[N]) (n N, received bool) {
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
	// PopFrontFunc always leaves the inbox free and unlinked, so the owning
	// receiver always reclaims it — abandoned inboxes too.
	defer w.q.reclaimInbox(waitInbox)
	late, isLate := w.q.PopFrontFunc(
		waitInbox,
		confirmFn,
		func(ib *inbox[N]) {
			n, received = selectFn(ib.channel())
			if received {
				ib.emptied()
			}
		},
	)
	if isLate {
		return late, true
	}
	return n, received
}

// Listen registers r as a listener in the set: a registration with no
// goroutine blocked on it, in the same FIFO order as the waiters. After the
// registration it runs confirmFn, as WaitFunc does. It returns true when the
// registration stands: r receives once, the notification that takes it, on
// the notifying goroutine; the notification is then r's to settle
// (used-or-forwarded), as a woken waiter's is. The registration it returns
// lets the owner withdraw it later ([Waiters.Withdraw]). It returns false
// when confirmFn declined and the registration was withdrawn before any
// notification took it; r then never receives. A notifier may call r while
// holding its own locks: Receive must be short and must not re-enter it.
func (w *waiters[N, C, CT]) Listen(confirmFn func() bool, r Recipient[N]) (Registration[N], bool) {
	return w.q.Listen(confirmFn, r)
}

// Withdraw withdraws a standing listener's registration made by
// [Waiters.Listen] on this set, and reports whether it did. It returns false
// when a notification took the registration first: its recipient receives
// (or received) that notification all the same. A registration that was
// taken or withdrawn earlier withdraws nothing, even after its inbox was
// reused, so an owner may keep its last registration and withdraw it
// without knowing whether it was taken.
func (w *waiters[N, C, CT]) Withdraw(reg Registration[N]) bool {
	return w.q.Withdraw(reg)
}

// Wait registers a waiter and blocks until woken or context cancelled. It is
// for sets whose notifications carry no value: a received notification is
// dropped, and the caller's own re-check stands in for it.
func (w *waiters[N, C, CT]) Wait(ctx context.Context, confirmFn func() bool) error {
	var err error
	w.WaitFunc(confirmFn, func(waitCh <-chan N) (n N, received bool) {
		n, received, err = BasicWaitSelect(ctx, waitCh)
		return n, received
	})
	return err
}

// Empty reports whether nobody is registered in the set. It is a lock-free
// read: a party that registers and then finds the state its confirm wants
// is seen by a notifier that changes the state and then calls Empty.
func (w *waiters[N, C, CT]) Empty() bool { return w.q.empty() }

// Notify wakes one waiting goroutine with n and reports whether a parked
// waiter took it — n is then that party's to settle. On a miss it reports
// false and n dies with the report: the caller still holds the state the
// wake announced and answers for it (a source's walk is live inside its own
// mutex section, so no forward may run here; a work queue keeps the wake
// for its next sweep). This is both the queue relay (a listener's wake-one-
// worker action) and the work-supply wake.
//
//nolint:contextcheck // background context used only for tracing
func (w *waiters[N, C, CT]) Notify(n N) bool {
	return w.wakeOne(n)
}

// NotifyFunc is Notify with a notification that claimFn makes from n once a
// waiter is claimed. That waiter cannot give up meanwhile: it waits for the
// notification, however long claimFn takes.
func (w *waiters[N, C, CT]) NotifyFunc(n N, claimFn func(N) N) bool {
	return w.q.TryPushBackFunc(n, claimFn)
}

// Reset checks that the waiter set is at rest. It is for single-owner
// lifecycle points that are quiescent by construction (a pooled owner's
// per-cycle reset): a waiter leaves the set when it is woken or gives up, so
// a registration still present is a framework bug and panics.
func (w *waiters[N, C, CT]) Reset() {
	if !w.q.empty() {
		panic("rdvq: Waiters.Reset with a waiter registered")
	}
}

// wakeOne pushes a wake to a parked waiter, returning whether one took it.
//
//nolint:contextcheck // background context used only for tracing
func (w *waiters[N, C, CT]) wakeOne(n N) bool {
	traceRegion := "rdvq.Waiters.wakeOne"
	defer trace.StartRegion(context.Background(), traceRegion).End()
	trace.Logf(context.Background(), traceRegion, "Waiters=%p", w)

	return w.q.TryPushBack(n)
}

// NotifyAll wakes all waiting goroutines to re-check for work. A broadcast
// carries no source: every recipient re-derives the announced state itself.
//
//nolint:contextcheck // background context used only for tracing
func (w *waiters[N, C, CT]) NotifyAll() {
	traceRegion := "rdvq.Waiters.NotifyAll"
	defer trace.StartRegion(context.Background(), traceRegion).End()
	trace.Logf(context.Background(), traceRegion, "Waiters=%p", w)

	for w.q.TryPushBack(*new(N)) {
		// Keep waking until no parked waiter remains
	}
}
