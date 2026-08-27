// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package rdvq

import (
	"sync/atomic"
	"testing"
)

// countingSource records forwards, standing in for a pool whose wake died
// unused.
type countingSource struct {
	forwards atomic.Int64
}

func (s *countingSource) ForwardWake() { s.forwards.Add(1) }

// TestWaiter_DeliveredWakeCarriesSource pins the value transport: a Notify
// with a source-carrying wake lands it in the registered wait, and the owner
// can settle it by forwarding.
func TestWaiter_DeliveredWakeCarriesSource(t *testing.T) {
	w := &Waiter{}
	w.Init()
	src := &countingSource{}
	ch := w.Prepare()
	if !w.Notify(NewNotification(src)) {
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
	w := &Waiter{}
	w.Init()
	src := &countingSource{}
	_ = w.Prepare()
	if !w.Notify(NewNotification(src)) {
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
	w := &Waiters{}
	w.Init()
	src := &countingSource{}
	received := w.WaitFunc(
		func() bool { return true },
		func(<-chan Notification) bool {
			// The registration is live: deliver into it, then abandon
			// without receiving.
			if !w.Notify(NewNotification(src), nil) {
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
