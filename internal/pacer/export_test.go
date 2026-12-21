// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

//go:build unix

package pacer

import (
	"sync/atomic"
	"testing"
	"time"
)

const LagTolerance = netpollLagTolerance

// Gate is a netpoll gate whose canary the test drives: Service acts as the
// netpoll canary running, and nothing else services it.
type Gate struct {
	g       gate
	readies atomic.Int64
	onReady func()
}

// NewGate returns an open gate. onReady, if not nil, runs each time the gate
// makes its canary ready, on the goroutine that does.
func NewGate(onReady func()) *Gate {
	tg := &Gate{onReady: onReady}
	tg.g.init((*testCanary)(tg))
	return tg
}

type testCanary Gate

func (c *testCanary) ready() {
	c.readies.Add(1)
	if c.onReady != nil {
		c.onReady()
	}
}

func (tg *Gate) Pass()    { tg.g.pass() }
func (tg *Gate) Service() { tg.g.service() }
func (tg *Gate) Open() bool {
	return tg.g.open()
}

// Readies reports how many times the gate has made its canary ready.
func (tg *Gate) Readies() int64 { return tg.readies.Load() }

// ManualClock is the pacer's clock for a test: it stands still until Set.
type ManualClock struct{ t atomic.Int64 }

// UseManualClock replaces the pacer's clock for the rest of the test.
func UseManualClock(tb testing.TB) *ManualClock {
	tb.Helper()
	c := new(ManualClock)
	now := func() int64 { return c.t.Load() + 1 }
	nowHook.Store(&now)
	tb.Cleanup(func() { nowHook.Store(nil) })
	return c
}

func (c *ManualClock) Set(d time.Duration) { c.t.Store(int64(d)) }

// SetConfirmHook makes fn run at the start of every wait's confirmation
// step, after the waiter has registered, for the rest of the test.
func SetConfirmHook(tb testing.TB, fn func()) {
	tb.Helper()
	confirmHook.Store(&fn)
	tb.Cleanup(func() { confirmHook.Store(nil) })
}

// SetWokenHook makes fn run each time a waiter is woken, before it decides
// whether to forward the notification, for the rest of the test.
func SetWokenHook(tb testing.TB, fn func()) {
	tb.Helper()
	wokenHook.Store(&fn)
	tb.Cleanup(func() { wokenHook.Store(nil) })
}

// NetpollGateServiced reports whether the process's netpoll canary has been
// serviced on time since it was last armed.
func NetpollGateServiced() bool {
	return netpollGate.armedAt.Load() == 0 && !netpollGate.late.Load()
}
