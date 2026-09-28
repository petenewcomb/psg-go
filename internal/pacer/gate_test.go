// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

//go:build unix

package pacer_test

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/petenewcomb/streampool/internal/pacer"
	"github.com/stretchr/testify/require"
)

// failAfter bounds a wait that returns at once unless the gate is broken.
const failAfter = 5 * time.Second

// closeGate returns a gate that is closed because its canary has been armed
// for the full lag tolerance: armed at time 0, and the clock is now at the
// tolerance.
func closeGate(chk *require.Assertions, clock *pacer.ManualClock) *pacer.Gate {
	g := pacer.NewGate(nil)
	g.Pass()
	chk.EqualValues(1, g.Readies())
	clock.Set(pacer.LagTolerance)
	chk.False(g.Open())
	return g
}

func passAsync(g *pacer.Gate, done chan<- struct{}) {
	go func() {
		g.Pass()
		done <- struct{}{}
	}()
}

func receiveAll(chk *require.Assertions, ch <-chan struct{}, n int) {
	for range n {
		select {
		case <-ch:
		case <-time.After(failAfter):
			chk.FailNow("gate did not let a waiter pass")
		}
	}
}

func TestLateServiceKeepsGateClosed(t *testing.T) {
	chk := require.New(t)
	clock := pacer.UseManualClock(t)
	g := closeGate(chk, clock)

	g.Service()
	chk.EqualValues(2, g.Readies(), "a late service re-arms the canary")
	chk.False(g.Open(), "a late service keeps the gate closed")

	clock.Set(pacer.LagTolerance + pacer.LagTolerance/2)
	g.Service()
	chk.True(g.Open(), "an on-time service opens the gate")
}

func TestOnTimeServiceStartsNotificationChain(t *testing.T) {
	const n = 3
	chk := require.New(t)
	clock := pacer.UseManualClock(t)
	registered := make(chan struct{}, n)
	pacer.SetConfirmHook(t, func() { registered <- struct{}{} })
	g := closeGate(chk, clock)

	done := make(chan struct{}, n)
	for range n {
		passAsync(g, done)
	}
	receiveAll(chk, registered, n)
	chk.Empty(done, "waiters pass a closed gate")

	g.Service()
	chk.Empty(done, "a late service notifies nobody")

	clock.Set(pacer.LagTolerance + pacer.LagTolerance/2)
	g.Service()
	receiveAll(chk, done, n)
}

// A notification that reaches a waiter whose confirmation then finds the gate
// open is received late: the waiter passes as a woken one and forwards it.
func TestLateNotificationIsForwarded(t *testing.T) {
	chk := require.New(t)
	clock := pacer.UseManualClock(t)
	var calls atomic.Int32
	firstConfirming := make(chan struct{})
	releaseFirst := make(chan struct{})
	secondRegistered := make(chan struct{})
	pacer.SetConfirmHook(t, func() {
		switch calls.Add(1) {
		case 1:
			close(firstConfirming)
			<-releaseFirst
		case 2:
			close(secondRegistered)
		}
	})
	g := closeGate(chk, clock)

	done := make(chan struct{}, 2)
	passAsync(g, done)
	receiveAll(chk, firstConfirming, 1)
	passAsync(g, done)
	receiveAll(chk, secondRegistered, 1)

	// An on-time service notifies the first registration, whose owner then
	// finds the gate open.
	clock.Set(0)
	g.Service()
	chk.True(g.Open())
	close(releaseFirst)
	receiveAll(chk, done, 2)
}

func TestNetpollCanaryIsServiced(t *testing.T) {
	pacer.Wait()
	require.Eventually(t, pacer.NetpollGateServiced, failAfter, time.Millisecond)
}

func TestNotificationChainStopsWhenGateCloses(t *testing.T) {
	const n = 3
	chk := require.New(t)
	clock := pacer.UseManualClock(t)
	registered := make(chan struct{}, n)
	pacer.SetConfirmHook(t, func() { registered <- struct{}{} })
	g := closeGate(chk, clock)

	done := make(chan struct{}, n)
	for range n {
		passAsync(g, done)
	}
	receiveAll(chk, registered, n)
	g.Service()

	// The first woken waiter finds that another goroutine has passed and
	// armed the canary, and that the arm is already overdue.
	var woken atomic.Int32
	pacer.SetWokenHook(t, func() {
		if woken.Add(1) == 1 {
			g.Pass()
			clock.Set(2*pacer.LagTolerance + pacer.LagTolerance/2)
		}
	})
	clock.Set(pacer.LagTolerance + pacer.LagTolerance/2)
	g.Service()
	receiveAll(chk, done, 1)
	chk.False(g.Open())
	chk.Never(func() bool { return len(done) > 0 }, 100*time.Millisecond, time.Millisecond,
		"the chain stops when the gate closes")

	g.Service()
	chk.False(g.Open())
	clock.Set(3 * pacer.LagTolerance)
	g.Service()
	receiveAll(chk, done, n-1)
}
