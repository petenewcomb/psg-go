// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

//go:build unix

package pacer

import (
	"time"

	"github.com/petenewcomb/streampool/internal/rdvq"
)

// New work is what comes from outside the work that the process has started. It waits
// at the netpoll gate behind every other goroutine that waits there, and in order
// of arrival: nothing new passes while something waits.

// HoldsNewWork reports whether new work has to wait at the netpoll gate
// ([WaitNewWork]). If not, the caller has passed.
func HoldsNewWork() bool {
	netpollGateStart.Do(startNetpollGate)
	return netpollGate.holdsNewWork()
}

// WaitNewWork waits at the netpoll gate. It returns false if done or timeout ended
// the wait.
func WaitNewWork(done <-chan struct{}, timeout <-chan time.Time) bool {
	return netpollGate.waitNewWork(done, timeout)
}

// NewWorkDone is called when new work that passed the gate has ended. It lets the next
// in: with the gate closed, only every second time, so that less and less is
// inside.
func NewWorkDone() {
	netpollGate.newWorkDone()
}

func (g *gate) holdsNewWork() bool {
	if g.newWorkMustWait() || !g.newWork.Empty() {
		return true
	}
	g.arm()
	return false
}

func (g *gate) newWorkMustWait() bool { return !g.open() || !g.waiters.Empty() }

func (g *gate) waitNewWork(done <-chan struct{}, timeout <-chan time.Time) bool {
	behind := !g.newWork.Empty()
	ended := false
	_, woken := g.newWork.WaitFunc(func() bool {
		g.arm() // the service that follows notifies
		return behind || g.newWorkMustWait()
	}, func(ch <-chan rdvq.Nudge) (rdvq.Nudge, bool) {
		select {
		case n := <-ch:
			return n, true
		case <-done:
		case <-timeout:
		}
		ended = true
		return rdvq.Nudge{}, false
	})
	if woken && g.open() {
		g.notifyNext()
	}
	g.arm()
	return woken || !ended
}

func (g *gate) newWorkDone() {
	if g.newWork.Empty() || !g.open() && g.left.Add(1)%2 == 0 {
		return
	}
	g.newWork.Notify(rdvq.Nudge{})
}

// notifyNext notifies the longest waiter, new work only if nothing else waits.
func (g *gate) notifyNext() {
	if !g.waiters.Notify(rdvq.Nudge{}) {
		g.newWork.Notify(rdvq.Nudge{})
	}
}
