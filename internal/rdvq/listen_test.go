// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package rdvq

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestWaiters() *Waiters[Nudge] {
	w := &Waiters[Nudge]{}
	w.Init()
	return w
}

func TestWaiters_ListenerFiresOnNotify(t *testing.T) {
	w := newTestWaiters()
	var fired atomic.Int32
	require.True(t, w.ListenFunc(func() bool { return true }, func(Nudge) { fired.Add(1) }))
	assert.Zero(t, fired.Load())
	assert.True(t, w.Notify(Nudge{}), "a listener takes the notification")
	assert.Equal(t, int32(1), fired.Load())
	assert.False(t, w.Notify(Nudge{}), "one-shot: nothing left to take it")
	assert.Equal(t, int32(1), fired.Load())
	w.Reset()
}

func TestWaiters_ListenerWithdrawnWhenConfirmDeclines(t *testing.T) {
	w := newTestWaiters()
	var fired atomic.Int32
	assert.False(t, w.ListenFunc(func() bool { return false }, func(Nudge) { fired.Add(1) }))
	assert.False(t, w.Notify(Nudge{}))
	assert.Zero(t, fired.Load())
	w.Reset()
}

// TestWaiters_ListenersAndWaitersShareOneOrder: a listener registered before
// a waiting goroutine is notified before it, and the goroutine after.
func TestWaiters_ListenersAndWaitersShareOneOrder(t *testing.T) {
	w := newTestWaiters()
	var order []string
	var mu sync.Mutex
	note := func(s string) { mu.Lock(); order = append(order, s); mu.Unlock() }
	require.True(t, w.ListenFunc(func() bool { return true }, func(Nudge) { note("listener") }))
	parked := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, got := w.WaitFunc(func() bool { close(parked); return true }, func(ch <-chan Nudge) (Nudge, bool) {
			n := <-ch
			return n, true
		})
		if got {
			note("waiter")
		}
	}()
	<-parked
	require.True(t, w.Notify(Nudge{}))
	require.True(t, w.Notify(Nudge{}))
	<-done
	assert.Equal(t, []string{"listener", "waiter"}, order)
	w.Reset()
}

func TestWaiters_NotifyAllFiresEveryListener(t *testing.T) {
	w := newTestWaiters()
	var fired atomic.Int32
	for range 5 {
		require.True(t, w.ListenFunc(func() bool { return true }, func(Nudge) { fired.Add(1) }))
	}
	w.NotifyAll()
	assert.Equal(t, int32(5), fired.Load())
	w.Reset()
}

// TestWaiters_ListenerExactlyOnceUnderRace: a notification racing the
// withdrawal either fires the listener or finds it withdrawn, never both and
// never neither; the inboxes recycle through the shared pool meanwhile.
func TestWaiters_ListenerExactlyOnceUnderRace(t *testing.T) {
	w := newTestWaiters()
	const rounds = 20000
	var claimed, withdrawn int
	for i := range rounds {
		var fired atomic.Int32
		start := make(chan struct{})
		var notified atomic.Bool
		notifierDone := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer close(notifierDone)
			<-start
			notified.Store(w.Notify(Nudge{}))
		}()
		standing := w.ListenFunc(func() bool {
			close(start)
			if i%2 == 0 {
				// Odd rounds race freely; even rounds let the notifier claim
				// first, so the withdrawal's abandon loses.
				select {
				case <-notifierDone:
				case <-time.After(time.Second):
				}
			}
			return false
		}, func(Nudge) { fired.Add(1) })
		wg.Wait()
		if standing {
			claimed++
			require.Equal(t, int32(1), fired.Load(), "round %d: claimed during withdrawal, fn runs once", i)
			require.True(t, notified.Load())
		} else {
			withdrawn++
			require.Zero(t, fired.Load(), "round %d: withdrawn, fn never runs", i)
			require.False(t, notified.Load(), "round %d: nothing took the notification", i)
		}
	}
	t.Logf("claimed during withdrawal %d, withdrawn %d", claimed, withdrawn)
	assert.Positive(t, claimed, "the abandon-loses path was exercised")
	assert.Positive(t, withdrawn, "the abandon-wins path was exercised")
	w.Reset()
}

// TestWaiters_StaleWithdrawalCannotTakeAReusedInbox: a registrar whose confirm
// is still running when a notifier claims its listener, runs fn and frees the
// inbox, must not then withdraw a new registration that reused the inbox.
func TestWaiters_StaleWithdrawalCannotTakeAReusedInbox(t *testing.T) {
	w := newTestWaiters()
	var first, second atomic.Int32
	inConfirm := make(chan struct{})
	release := make(chan struct{})
	done := make(chan bool, 1)
	go func() {
		done <- w.ListenFunc(func() bool {
			close(inConfirm)
			<-release
			return false // decline: try to withdraw
		}, func(Nudge) { first.Add(1) })
	}()
	<-inConfirm
	require.True(t, w.Notify(Nudge{}), "the notifier claims the first listener")
	require.Equal(t, int32(1), first.Load())
	// The freed inbox goes back to the pool; a new listener likely reuses it.
	require.True(t, w.ListenFunc(func() bool { return true }, func(Nudge) { second.Add(1) }))
	close(release)
	assert.True(t, <-done, "the first registrar lost to the claim")
	assert.True(t, w.Notify(Nudge{}), "the second registration is intact")
	assert.Equal(t, int32(1), second.Load())
	w.Reset()
}
