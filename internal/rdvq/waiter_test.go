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
	var w Waiter[testWake]
	w.Init()

	// Notify with no wait in flight: no-op.
	w.Notify(testWake{})

	// Prepare → Notify → receive → Finish(received).
	ch := w.prepare()
	w.Notify(testWake{})
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Fatal("wake not delivered to prepared waiter")
	}
	w.finish(true)

	// Prepare → no wake → Finish(!received) abandons; a later Notify is inert.
	abandonedCh := w.prepare()
	w.finish(false)
	w.Notify(testWake{})
	select {
	case <-abandonedCh:
		t.Fatal("wake delivered against an abandoned wait")
	default:
	}

	// Lost-abandon race: Notify lands after the owner's select gave up but
	// before Finish — Finish drains the inbound wake and the waiter is reusable.
	_ = w.prepare()
	w.Notify(testWake{})
	w.finish(false)
	ch = w.prepare()
	w.Notify(testWake{})
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Fatal("waiter not reusable after a drained lost-abandon wake")
	}
	w.finish(true)
}

// Waiter.WaitFunc is one park under register-then-confirm: the wait is in
// flight only inside the call, a declining confirm parks nothing, and a wake
// that lands inside the select is received and finished.
func TestWaiterWaitFunc(t *testing.T) {
	var w Waiter[testWake]
	w.Init()

	// A declining confirm: registered for the confirm, finished without a
	// select; a Notify afterwards finds no wait in flight.
	selected := false
	_, received := w.WaitFunc(
		func() bool { return false },
		func(<-chan testWake) (testWake, bool) { selected = true; return testWake{}, true },
	)
	if received || selected {
		t.Fatal("a declining confirm must park nothing")
	}
	if w.Notify(testWake{}) {
		t.Fatal("no wait may be in flight outside WaitFunc")
	}

	// A confirming park: the wake is deliverable only while the select runs.
	if w.Notify(testWake{}) {
		t.Fatal("no wait may be in flight before WaitFunc")
	}
	_, received = w.WaitFunc(
		func() bool { return true },
		func(ch <-chan testWake) (testWake, bool) {
			if !w.Notify(testWake{}) {
				t.Fatal("a wake inside the select must land")
			}
			select {
			case <-ch:
				return testWake{}, true
			case <-time.After(time.Second):
				t.Fatal("landed wake not delivered")
				return testWake{}, false
			}
		},
	)
	if !received {
		t.Fatal("the received wake must be reported")
	}
	if w.Notify(testWake{}) {
		t.Fatal("no wait may be in flight after WaitFunc")
	}
}
