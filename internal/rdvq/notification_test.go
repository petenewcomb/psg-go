// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package rdvq

import (
	"testing"
)

// TestWaiter_DeliveredWakeCarriesSource pins the value transport: a Notify
// with a source-carrying wake lands it in the registered wait, and the owner
// can settle it by forwarding.
func TestWaiter_DeliveredWakeCarriesSource(t *testing.T) {
	w := &Waiter[testWake]{}
	w.Init()
	src := &countingSource{}
	ch := w.Prepare()
	if !w.Notify(testWake{src: src}) {
		t.Fatal("expected the wake to land in the registered wait")
	}
	n := <-ch
	w.Finish(true)
	if !n.Conserved() {
		t.Fatal("expected the received wake to carry its source")
	}
	n.Forward()
	if got := src.forwards.Load(); got != 1 {
		t.Fatalf("expected 1 forward, got %d", got)
	}
}

// TestWaiter_FinishDrainForwards pins the drain arm of the used-or-forwarded
// contract: a wake delivered after the owner's select gave up is drained by
// Finish and forwarded to its source, never dropped.
func TestWaiter_FinishDrainForwards(t *testing.T) {
	w := &Waiter[testWake]{}
	w.Init()
	src := &countingSource{}
	_ = w.Prepare()
	if !w.Notify(testWake{src: src}) {
		t.Fatal("expected the wake to land in the registered wait")
	}
	w.Finish(false) // did not receive: drains the inbound wake
	if got := src.forwards.Load(); got != 1 {
		t.Fatalf("expected the drained wake to be forwarded once, got %d", got)
	}
}

// TestWaiters_AbandonedDeliveryForwards pins the orphan arm: a wake landing
// in a registration its owner abandons is forwarded on reclaim.
func TestWaiters_AbandonedDeliveryForwards(t *testing.T) {
	w := &Waiters[testWake]{}
	w.Init(nil)
	src := &countingSource{}
	received := w.WaitFunc(
		func() bool { return true },
		func(<-chan testWake) bool {
			// The registration is live: deliver into it, then abandon
			// without receiving.
			if !w.Notify(testWake{src: src}) {
				t.Fatal("expected the wake to land in the registered inbox")
			}
			return false
		},
	)
	if received {
		t.Fatal("the wait abandoned; it must not report received")
	}
	if got := src.forwards.Load(); got != 1 {
		t.Fatalf("expected the orphaned wake to be forwarded once, got %d", got)
	}
}
