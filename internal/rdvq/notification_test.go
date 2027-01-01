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
	ch := w.prepare()
	if !w.Notify(testWake{src: src}) {
		t.Fatal("expected the wake to land in the registered wait")
	}
	n := <-ch
	w.finish(true)
	if !n.Conserved() {
		t.Fatal("expected the received wake to carry its source")
	}
	n.Forward()
	if got := src.forwards.Load(); got != 1 {
		t.Fatalf("expected 1 forward, got %d", got)
	}
}

// TestWaiter_LateDeliveryIsReceived pins the late arm: a wake that lands as
// the owner withdraws — its confirm declined, or its select took another case
// — is returned to the owner as received, unsettled, never forwarded by the
// transport.
func TestWaiter_LateDeliveryIsReceived(t *testing.T) {
	for _, declineConfirm := range []bool{true, false} {
		w := &Waiter[testWake]{}
		w.Init()
		src := &countingSource{}
		deliver := func() {
			if !w.Notify(testWake{src: src}) {
				t.Fatal("expected the wake to land in the registered wait")
			}
		}
		n, received := w.WaitFunc(
			func() bool {
				if declineConfirm {
					deliver()
					return false
				}
				return true
			},
			func(<-chan testWake) (testWake, bool) {
				deliver() // then take another case without receiving
				return testWake{}, false
			},
		)
		if !received || n.src != src {
			t.Fatalf("declineConfirm=%v: the late wake must be received with its source", declineConfirm)
		}
		if got := src.forwards.Load(); got != 0 {
			t.Fatalf("declineConfirm=%v: the transport must not settle a received wake, got %d forwards",
				declineConfirm, got)
		}
	}
}

// TestWaiters_LateDeliveryIsReceived pins the same arm for a waiter set.
func TestWaiters_LateDeliveryIsReceived(t *testing.T) {
	for _, declineConfirm := range []bool{true, false} {
		w := &Waiters[testWake]{}
		w.Init()
		src := &countingSource{}
		deliver := func() {
			if !w.Notify(testWake{src: src}) {
				t.Fatal("expected the wake to land in the registered inbox")
			}
		}
		n, received := w.WaitFunc(
			func() bool {
				if declineConfirm {
					deliver()
					return false
				}
				return true
			},
			func(<-chan testWake) (testWake, bool) {
				deliver() // then take another case without receiving
				return testWake{}, false
			},
		)
		if !received || n.src != src {
			t.Fatalf("declineConfirm=%v: the late wake must be received with its source", declineConfirm)
		}
		if got := src.forwards.Load(); got != 0 {
			t.Fatalf("declineConfirm=%v: the transport must not settle a received wake, got %d forwards",
				declineConfirm, got)
		}
	}
}
