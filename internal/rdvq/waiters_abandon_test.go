// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package rdvq

import (
	"testing"
	"time"
)

// BenchmarkWaitersAbandon models the blockAcquire abort pattern: a waiter registers
// (links its inbox into emptyInboxes) and then aborts via confirmFn (a permit became
// available) WITHOUT a Notify ever taking it. The aborting waiter unlinks its own
// inbox, so nothing lingers and steady-state allocs are 0.
func BenchmarkWaitersAbandon(b *testing.B) {
	var w Waiters[testWake]
	w.Init()
	abort := func() bool { return false } // confirmFn: a permit is available; abort the wait
	sel := func(<-chan testWake) (testWake, bool) { return testWake{}, false }
	b.ReportAllocs()
	for b.Loop() {
		w.WaitFunc(abort, sel)
	}
}

// BenchmarkWaitersNotified is the control: every registration is matched by a Notify
// that takes it, and steady-state allocs are ~0.
func BenchmarkWaitersNotified(b *testing.B) {
	var w Waiters[testWake]
	w.Init()
	confirm := func() bool { return true } // proceed to block
	sel := func(ch <-chan testWake) (testWake, bool) { <-ch; return testWake{}, true }
	b.ReportAllocs()
	for b.Loop() {
		done := make(chan struct{})
		go func() { w.WaitFunc(confirm, sel); close(done) }()
		for !w.wakeOne(testWake{}) { // pop the registered waiter
		}
		<-done
	}
}

// TestWaitersAbandonsKeepLiveWaitersInOrder guards what abandoned registrations must
// leave alone: A registers and parks, then B; then a run of register-and-abandon
// waiters comes and goes. Each abandon unlinks only its own inbox, so the first Notify
// still reaches A — the longest waiter — and the second reaches B.
func TestWaitersAbandonsKeepLiveWaitersInOrder(t *testing.T) {
	var w Waiters[testWake]
	w.Init()

	park := func(registered, got chan struct{}) {
		w.WaitFunc(
			func() bool { close(registered); return true }, // register, signal, then park
			func(ch <-chan testWake) (testWake, bool) { <-ch; close(got); return testWake{}, true },
		)
	}
	aRegistered, gotA := make(chan struct{}), make(chan struct{})
	bRegistered, gotB := make(chan struct{}), make(chan struct{})
	go park(aRegistered, gotA)
	<-aRegistered // A's inbox is now linked in emptyInboxes
	go park(bRegistered, gotB)
	<-bRegistered

	for range 10 {
		w.WaitFunc(
			func() bool { return false }, // abort → abandon
			func(<-chan testWake) (testWake, bool) { return testWake{}, false },
		)
	}

	if !w.wakeOne(testWake{}) {
		t.Fatal("Notify found no waiter: an abandon dropped a live waiter (lost wakeup)")
	}
	select {
	case <-gotA:
	case <-gotB:
		t.Fatal("first Notify reached B: abandons disturbed the waiting order")
	case <-time.After(2 * time.Second):
		t.Fatal("live waiter A was not woken after abandons")
	}
	if !w.wakeOne(testWake{}) {
		t.Fatal("second Notify found no waiter")
	}
	select {
	case <-gotB:
	case <-time.After(2 * time.Second):
		t.Fatal("live waiter B was not woken")
	}
}
