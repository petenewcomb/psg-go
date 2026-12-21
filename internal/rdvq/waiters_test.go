// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package rdvq_test

import (
	"sync"
	"testing"
	"time"

	"github.com/petenewcomb/streampool/internal/rdvq"
	"github.com/stretchr/testify/assert"
)

func TestWaiters_BasicNotification(t *testing.T) {
	var waiters rdvq.Waiters[testWake]
	waiters.Init()

	notified := make(chan bool, 1)
	waiterStarted := make(chan struct{})

	go func() {
		close(waiterStarted) // Signal that waiter is created

		_, received := waiters.WaitFunc(
			func() bool { return true },
			func(waitCh <-chan testWake) (testWake, bool) {
				<-waitCh
				return testWake{}, true
			},
		)
		notified <- received
	}()

	// Wait for waiter to be created and start waiting
	<-waiterStarted
	time.Sleep(10 * time.Millisecond)

	// Send notification
	waiters.Notify(testWake{})

	// Should receive notification
	select {
	case result := <-notified:
		assert.True(t, result)
	case <-time.After(100 * time.Millisecond):
		t.Fatal("Notification not received")
	}
}

func TestWaiters_VerificationFunction(t *testing.T) {
	var waiters rdvq.Waiters[testWake]
	waiters.Init()

	selectCalled := false
	waiters.WaitFunc(
		func() bool { return false },
		func(<-chan testWake) (testWake, bool) {
			selectCalled = true
			return testWake{}, false
		},
	)

	// Verification returned false, so select function should not be called
	assert.False(t, selectCalled)
}

func TestWaiters_VerificationPreventsRace(t *testing.T) {
	var waiters rdvq.Waiters[testWake]
	waiters.Init()

	workReady := false
	var mu sync.Mutex

	// Start the waiter in a goroutine
	waitResult := make(chan bool, 1)
	waiterStarted := make(chan struct{})

	go func() {
		close(waiterStarted)

		_, received := waiters.WaitFunc(
			func() bool {
				mu.Lock()
				defer mu.Unlock()
				return !workReady // Continue waiting only if no work ready
			},
			func(waitCh <-chan testWake) (testWake, bool) {
				// When verification succeeds, this should be called and block
				<-waitCh
				return testWake{}, true
			},
		)
		waitResult <- received
	}()

	// Wait for waiter to start
	<-waiterStarted
	time.Sleep(10 * time.Millisecond)

	// Send notification while no work is ready - should trigger select function
	waiters.Notify(testWake{})

	// Waiter should receive notification and return SelectWaitSignaled
	select {
	case result := <-waitResult:
		assert.True(t, result) // Should return SelectWaitSignaled since waiter was notified
	case <-time.After(100 * time.Millisecond):
		t.Fatal("rdvq.Waiter[testWake] did not respond to notification")
	}
}

func TestWaiters_VerificationPreventsFalseWait(t *testing.T) {
	var waiters rdvq.Waiters[testWake]
	waiters.Init()

	workReady := true // Work is immediately ready

	selectCalled := false
	waiters.WaitFunc(
		func() bool {
			return !workReady // Should return false (don't wait)
		},
		func(<-chan testWake) (testWake, bool) {
			selectCalled = true
			return testWake{}, false
		},
	)

	// Verification should have prevented waiting
	assert.False(t, selectCalled) // Select function should not be called
}

func TestWaiters_MultipleWaiters(t *testing.T) {
	var waiters rdvq.Waiters[testWake]
	waiters.Init()

	numWaiters := 5
	notifications := make(chan int, numWaiters)

	// Start multiple waiters
	for i := 0; i < numWaiters; i++ {
		waiterID := i

		go func(id int) {
			_, received := waiters.WaitFunc(
				func() bool { return true },
				func(waitCh <-chan testWake) (testWake, bool) {
					select {
					case <-waitCh:
						return testWake{}, true
					case <-time.After(200 * time.Millisecond):
						return testWake{}, false
					}
				},
			)
			if received {
				notifications <- id
			} else {
				notifications <- -1 // Indicate timeout/abort
			}
		}(waiterID)
	}

	// Give waiters time to register
	time.Sleep(20 * time.Millisecond)

	// Send notifications one by one
	for i := 0; i < numWaiters; i++ {
		waiters.Notify(testWake{})
	}

	// Collect notifications
	received := make(map[int]bool)
	for i := 0; i < numWaiters; i++ {
		select {
		case waiterID := <-notifications:
			assert.NotEqual(t, -1, waiterID, "rdvq.Waiter[testWake] timed out")
			assert.False(t, received[waiterID], "rdvq.Waiter[testWake] %d notified multiple times", waiterID)
			received[waiterID] = true
		case <-time.After(500 * time.Millisecond):
			t.Fatalf("Did not receive notification %d", i)
		}
	}

	// All waiters should have been notified
	assert.Len(t, received, numWaiters)
}

func TestWaiters_NotifyAll(t *testing.T) {
	var waiters rdvq.Waiters[testWake]
	waiters.Init()

	numWaiters := 3
	notifications := make(chan bool, numWaiters)

	// Start multiple waiters
	for i := 0; i < numWaiters; i++ {
		go func() {
			_, received := waiters.WaitFunc(
				func() bool { return true },
				func(waitCh <-chan testWake) (testWake, bool) {
					select {
					case <-waitCh:
						return testWake{}, true
					case <-time.After(200 * time.Millisecond):
						return testWake{}, false
					}
				},
			)
			notifications <- received
		}()
	}

	// Give waiters time to register
	time.Sleep(20 * time.Millisecond)

	// Notify all at once
	waiters.NotifyAll()

	// All waiters should be notified
	for i := 0; i < numWaiters; i++ {
		select {
		case notified := <-notifications:
			assert.True(t, notified, "rdvq.Waiter[testWake] %d was not notified", i)
		case <-time.After(200 * time.Millisecond):
			t.Fatalf("rdvq.Waiter[testWake] %d did not receive notification", i)
		}
	}
}

func TestWaiters_OrphanedNotifications(t *testing.T) {
	var waiters rdvq.Waiters[testWake]
	waiters.Init()

	// Start waiting but abandon immediately
	go func() {
		waiters.WaitFunc(
			func() bool { return true },
			func(<-chan testWake) (testWake, bool) {
				// Abandon immediately - don't wait on channel
				return testWake{}, false
			},
		)
	}()

	// Give waiter time to register and abandon
	time.Sleep(10 * time.Millisecond)

	// Send a notification aimed at the abandoned registration: it either loses
	// the claim race (stale hint, miss dropped — the nil handler) or wins it
	// (the abandoner drains the orphaned wake). Neither path may strand the
	// waiter below, which gets its own notification.
	waiters.Notify(testWake{})

	notified := make(chan bool, 1)
	go func() {
		_, received := waiters.WaitFunc(
			func() bool { return true },
			func(waitCh <-chan testWake) (testWake, bool) {
				select {
				case <-waitCh:
					return testWake{}, true
				case <-time.After(50 * time.Millisecond):
					return testWake{}, false
				}
			},
		)
		notified <- received
	}()

	// Give new waiter time to process orphaned notification
	time.Sleep(20 * time.Millisecond)

	// Send another notification for the new waiter
	waiters.Notify(testWake{})

	// Should receive notification (either orphaned one or new one)
	select {
	case result := <-notified:
		assert.True(t, result)
	case <-time.After(100 * time.Millisecond):
		t.Fatal("New waiter did not receive notification")
	}
}
