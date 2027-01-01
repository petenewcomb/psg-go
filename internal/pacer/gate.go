// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

//go:build unix

package pacer

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/petenewcomb/streampool/internal/rdvq"
)

// netpollLagTolerance is the longest lag (arm to service) at which the
// netpoll canary counts as on time. It is the knee measured on one machine,
// not a value the design dictates: see "Lag tolerance" in the design record.
const netpollLagTolerance = 500 * time.Microsecond

var (
	netpollGate      gate
	netpollGateStart sync.Once
)

func passNetpollGate() {
	netpollGateStart.Do(startNetpollGate)
	netpollGate.pass()
}

// startNetpollGate opens the canary's descriptor and starts the netpoll
// canary, which then runs for the life of the process.
func startNetpollGate() {
	c, err := openCanary()
	if err != nil {
		panic(err)
	}
	netpollGate.init(c)
	go func() {
		for {
			if err := c.wait(); err != nil {
				panic(err)
			}
			netpollGate.service()
		}
	}()
}

// descriptor is the canary's lossless descriptor: the netpoll canary waits
// in a read on it through netpoll.
type descriptor interface {
	// ready makes the descriptor readable at once. It does not block.
	ready()
}

// gate is the netpoll gate and the state of the netpoll canary that sets it.
// The gate is open when the canary's last service was on time and the canary
// is not now armed for longer than netpollLagTolerance; otherwise it is
// closed. A late service keeps it closed: only an on-time service opens it.
type gate struct {
	// armedAt is the time (see now) the canary was last armed, or 0 when
	// the canary has been serviced since.
	armedAt atomic.Int64
	// late is set when the canary's last service was late.
	late    atomic.Bool
	waiters rdvq.Waiters[rdvq.Nudge]
	// newWork has the goroutines that bring new work (WaitNew). They come after waiters.
	newWork rdvq.Waiters[rdvq.Nudge]
	// left counts the calls of NewWorkDone that found a waiter with the gate closed.
	left   atomic.Uint32
	canary descriptor
}

func (g *gate) init(canary descriptor) {
	g.canary = canary
	g.waiters.Init()
	g.newWork.Init()
}

// pass returns when the calling goroutine may pass the gate. A goroutine
// that finds the gate closed waits for a notification; a woken goroutine —
// including one whose confirmation found the gate open after a notification
// had already reached it — always passes, and forwards the notification to
// the next waiter while the gate is open (the notification chain). A passing
// goroutine that finds the canary serviced arms it.
func (g *gate) pass() {
	if !g.open() {
		if _, woken := g.waiters.WaitFunc(g.confirmClosed, receive); woken {
			if hook := wokenHook.Load(); hook != nil {
				(*hook)()
			}
			if g.open() {
				g.notifyNext()
			}
		}
	}
	g.arm()
}

// open reports whether the gate is open.
func (g *gate) open() bool {
	if g.late.Load() {
		return false
	}
	a := g.armedAt.Load()
	return a == 0 || now()-a < int64(netpollLagTolerance)
}

// confirmClosed is the confirmation step of a wait: it runs after the
// waiter registers and reports whether the waiter is to park.
func (g *gate) confirmClosed() bool {
	if hook := confirmHook.Load(); hook != nil {
		(*hook)()
	}
	return !g.open()
}

func receive(ch <-chan rdvq.Nudge) (rdvq.Nudge, bool) {
	return <-ch, true
}

// arm arms the canary if it has been serviced since it was last armed.
func (g *gate) arm() {
	if g.armedAt.Load() == 0 && g.armedAt.CompareAndSwap(0, now()) {
		g.canary.ready()
	}
}

// service is the netpoll canary's action each time it runs after an arm. A
// late service keeps the gate closed and re-arms the canary at once, because
// the goroutines that would arm it are waiting. An on-time service opens the
// gate and starts a notification chain.
func (g *gate) service() {
	t := now()
	if t-g.armedAt.Load() >= int64(netpollLagTolerance) {
		g.late.Store(true)
		g.armedAt.Store(t)
		g.canary.ready()
		return
	}
	g.late.Store(false)
	g.armedAt.Store(0)
	g.notifyNext()
}

var epoch = time.Now()

// now returns the monotonic time since the package was loaded, plus one so
// that it is never 0, armedAt's "serviced" value.
func now() int64 {
	if hook := nowHook.Load(); hook != nil {
		return (*hook)()
	}
	return int64(time.Since(epoch)) + 1
}

// Test hooks, nil outside tests. They are atomic because the process's
// netpoll canary may run while a test sets them.
var (
	confirmHook atomic.Pointer[func()]
	wokenHook   atomic.Pointer[func()]
	nowHook     atomic.Pointer[func() int64]
)
