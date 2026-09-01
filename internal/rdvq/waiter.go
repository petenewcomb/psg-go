// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package rdvq

// Waiter is a caller-owned, single-consumer park point: one goroutine prepares
// a wait, composes the returned channel into its own select, and finishes the
// wait whether or not it was woken. A notifier holding a *Waiter (e.g. as a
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

// Prepare registers a fresh wait and returns the channel to compose into the
// owner's select. Per the park protocol, the owner must re-check its condition
// after Prepare and before blocking, and must pair every Prepare with a Finish.
// A received [Notification] is the owner's to settle (used-or-forwarded).
func (w *Waiter[N]) Prepare() <-chan N {
	g, s := w.ib.loadState()
	if s != inboxFree || !w.ib.register(g) {
		panic("rdvq: Waiter.Prepare while a wait is already in flight")
	}
	return w.ib.ch
}

// Finish ends the wait begun by Prepare. received reports whether the owner's
// select took the wake from the channel. When it did not, Finish abandons the
// registration — or, if a wake was already inbound, drains and forwards it:
// the owner is running and re-checks on its own, so its own condition is
// covered, but the wake's source is owed its resumption.
func (w *Waiter[N]) Finish(received bool) {
	g, s := w.ib.loadState()
	switch {
	case received:
		if s != inboxDelivering || !w.ib.finishReceive(g) {
			panic("rdvq: Waiter.Finish(received) without a delivery in flight")
		}
	case s == inboxWaiting && w.ib.abandon(g):
		// Won the abandon: no wake was inbound; the generation bump inerts any
		// notifier still holding this wait's registration.
	default:
		// Lost the abandon: a notifier claimed between the owner's select and
		// this Finish, so a wake is inbound. Drain it, close out, and forward —
		// with no lock held, per the Notification contract.
		n := <-w.ib.ch
		w.ib.finishReceive(g)
		n.Forward()
	}
}

// WaitFunc runs one park under the register-then-confirm protocol, exactly
// as [Waiters.WaitFunc] does for a waiter set: Prepare the wait, run
// confirmFn, and only if it reports that the owner should still wait run
// selectFn with the wait channel; the wait is finished either way, so no
// registration outlives the call. It reports whether selectFn received the
// wake. The wait is in flight only inside this call — an owner that runs
// other work between parks (a block-and-help pump) is deaf to deliveries
// while it does, which is the truth: no goroutine is engaged to take them.
func (w *Waiter[N]) WaitFunc(confirmFn func() bool, selectFn WaitSelectFunc[N]) bool {
	ch := w.Prepare()
	if !confirmFn() {
		w.Finish(false)
		return false
	}
	received := selectFn(ch)
	w.Finish(received)
	return received
}

// Notify wakes the waiter with n if a wait is in flight; otherwise it is a
// no-op, reported false. Safe to call from any goroutine, concurrently: the
// delivery claim is a CAS, and the winner's send has exclusive rights to the
// cap-1 channel. A true report means the wake landed in a registered wait —
// the owner either receives it or drains-and-forwards it at Finish, so no
// landed wake dies unsettled. On a false report n dies with the report; the
// caller still holds the state the wake announced and answers for it.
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
// borrower). Finish leaves the state free, so there is nothing to clear.
func (w *Waiter[N]) Reset() {}
