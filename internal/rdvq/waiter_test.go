// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package rdvq

import (
	"testing"
	"time"
)

// The Waiter protocol: Prepare/select/Finish on the owner side, gen-guarded
// Notify on the notifier side. Stale and spurious wakes are structurally
// harmless: a Notify against a finished wait is a no-op, and a wake that loses
// the abandon race is drained by Finish.
func TestWaiterProtocol(t *testing.T) {
	var w Waiter
	w.Init()

	// Notify with no wait in flight: no-op.
	w.Notify(Notification{})

	// Prepare → Notify → receive → Finish(received).
	ch := w.Prepare()
	w.Notify(Notification{})
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Fatal("wake not delivered to prepared waiter")
	}
	w.Finish(true)

	// Prepare → no wake → Finish(!received) abandons; a later Notify is inert.
	abandonedCh := w.Prepare()
	w.Finish(false)
	w.Notify(Notification{})
	select {
	case <-abandonedCh:
		t.Fatal("wake delivered against an abandoned wait")
	default:
	}

	// Lost-abandon race: Notify lands after the owner's select gave up but
	// before Finish — Finish drains the inbound wake and the waiter is reusable.
	_ = w.Prepare()
	w.Notify(Notification{})
	w.Finish(false)
	ch = w.Prepare()
	w.Notify(Notification{})
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Fatal("waiter not reusable after a drained lost-abandon wake")
	}
	w.Finish(true)
}

// Waiter.WaitFunc is one park under register-then-confirm: the wait is in
// flight only inside the call, a declining confirm parks nothing, and a wake
// that lands inside the select is received and finished.
func TestWaiterWaitFunc(t *testing.T) {
	var w Waiter
	w.Init()

	// A declining confirm: registered for the confirm, finished without a
	// select; a Notify afterwards finds no wait in flight.
	selected := false
	received := w.WaitFunc(
		func() bool { return false },
		func(<-chan Notification) bool { selected = true; return true },
	)
	if received || selected {
		t.Fatal("a declining confirm must park nothing")
	}
	if w.Notify(Notification{}) {
		t.Fatal("no wait may be in flight outside WaitFunc")
	}

	// A confirming park: the wake is deliverable only while the select runs.
	if w.Notify(Notification{}) {
		t.Fatal("no wait may be in flight before WaitFunc")
	}
	received = w.WaitFunc(
		func() bool { return true },
		func(ch <-chan Notification) bool {
			if !w.Notify(Notification{}) {
				t.Fatal("a wake inside the select must land")
			}
			select {
			case <-ch:
				return true
			case <-time.After(time.Second):
				t.Fatal("landed wake not delivered")
				return false
			}
		},
	)
	if !received {
		t.Fatal("the received wake must be reported")
	}
	if w.Notify(Notification{}) {
		t.Fatal("no wait may be in flight after WaitFunc")
	}
}
