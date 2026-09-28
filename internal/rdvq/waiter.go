// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package rdvq

// Waiter is a caller-owned, single-consumer park point: one goroutine parks on
// it with [Waiter.WaitFunc], composing the wait channel into its own select. A
// notifier holding a *Waiter (e.g. as a
// demand's attendant) wakes it with [Waiter.Notify], which is generation-guarded:
// a wake aimed at a wait the owner has already finished is a no-op, so spurious
// and stale wakes are safe by construction and every landed wake ends in the
// owner's confirm re-check.
//
// The zero value is not ready for use; call Init (or pool via omnipool, whose
// Init hook allocates the channel).
type Waiter[N Notification] struct {
	ib inbox[N]
}

// Init implements [omnipool.Initer]: allocates the wait channel.
func (w *Waiter[N]) Init() { w.ib.Init() }

// prepare registers a fresh wait and returns the channel for the owner's
// select.
func (w *Waiter[N]) prepare() <-chan N {
	g, s := w.ib.loadState()
	if s != inboxFree || !w.ib.register(g) {
		panic("rdvq: Waiter wait while a wait is already in flight")
	}
	return w.ib.ch
}

// finish ends the wait begun by prepare. received reports whether the owner's
// select took the wake from the channel. When it did not, finish abandons the
// registration — or, if a wake was already inbound, receives it and returns it
// as late.
func (w *Waiter[N]) finish(received bool) (late N, isLate bool) {
	g, s := w.ib.loadState()
	switch {
	case received:
		if s != inboxDelivering || !w.ib.finishReceive(g) {
			panic("rdvq: Waiter finished as received without a delivery in flight")
		}
		return late, false
	case s == inboxWaiting && w.ib.abandon(g):
		// Won the abandon: no wake was inbound; the generation bump inerts any
		// notifier still holding this wait's registration.
		return late, false
	default:
		// Lost the abandon: a notifier claimed between the owner's select and
		// this finish, so a wake is inbound.
		late = <-w.ib.ch
		w.ib.finishReceive(g)
		return late, true
	}
}

// WaitFunc runs one park under the register-then-confirm protocol, exactly
// as [Waiters.WaitFunc] does for a waiter set: register the wait, run
// confirmFn, and only if it reports that the owner should still wait run
// selectFn with the wait channel; the wait is finished either way, so no
// registration outlives the call. It returns the notification the owner
// received and whether it received one: through selectFn, or late — one that
// landed as the owner withdrew (confirmFn declined, or selectFn took another
// case). A received notification is the owner's to settle
// (used-or-forwarded). The wait is in flight only inside this call — an owner
// that runs other work between parks (a block-and-help pump) is deaf to
// deliveries while it does, which is the truth: no goroutine is engaged to
// take them.
func (w *Waiter[N]) WaitFunc(confirmFn func() bool, selectFn WaitSelectFunc[N]) (n N, received bool) {
	ch := w.prepare()
	if confirmFn() {
		n, received = selectFn(ch)
	}
	if late, isLate := w.finish(received); isLate {
		return late, true
	}
	return n, received
}

// Notify wakes the waiter with n if a wait is in flight; otherwise it is a
// no-op, reported false. Safe to call from any goroutine, concurrently: the
// delivery claim is a CAS, and the winner's send has exclusive rights to the
// cap-1 channel. A true report means the wake landed in a registered wait —
// the owner receives it, through its select or late, so no landed wake dies
// unsettled. On a false report n dies with the report; the caller still holds
// the state the wake announced and answers for it.
func (w *Waiter[N]) Notify(n N) bool {
	g, s := w.ib.loadState()
	if s != inboxWaiting || !w.ib.claimDeliver(g) {
		return false
	}
	w.ib.ch <- n
	return true
}

// Reset implements [omnipool.Resetter]: a recycled Waiter keeps its channel and
// generation (a whole-struct zeroing would drop both, and the generation is
// what keeps a stale attendant's late Notify inert-or-harmless for the next
// borrower). finish leaves the state free, so there is nothing to clear.
func (w *Waiter[N]) Reset() {}
