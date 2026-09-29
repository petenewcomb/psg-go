// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

// Package pacer guards the resources that are intrinsic to the process —
// resources that no limiter can model — by delaying the goroutines that add
// work to it. There is one pacer per process: in prose it is "streampool's
// pacer", to keep it apart from the Go runtime's GC pacer.
//
// Its first part is scheduler pacing, which delays a goroutine that is about to
// add a runnable goroutine. Start pacing makes it wait until a goroutine added
// earlier has started running, so new work does not displace the completion of
// work already admitted. The netpoll gate makes it wait while netpoll is
// starved: Go's runtime polls the network only when a processor runs out of
// runnable goroutines, or when sysmon finds that nobody has polled for 10 ms,
// so producers that never wait outside the process keep a goroutine whose
// descriptor is ready waiting for sysmon. The netpoll canary tells the gate
// when netpoll is starved.
//
// The design record is docs/plan/intrinsic-resources.md.
package pacer

import (
	"sync"
)

// Start is the start signal of one goroutine that the pool made runnable. The
// goroutine that makes it runnable takes an empty one ([NewStart]), records it
// as pending ([Start.Pending]) just before the act that makes the goroutine
// runnable, and hands it to that goroutine, which signals it as soon as it runs
// ([Start.Signal]).
type Start chan struct{}

var (
	emptyStarts   = sync.Pool{New: func() any { return make(Start, 1) }}
	pendingStarts sync.Pool
)

// Wait returns when the calling goroutine may add a runnable goroutine. It
// takes one pending start and waits for it to be signaled, then waits while
// the netpoll gate is closed. A pending start is usually one this processor
// recorded, but it can be another processor's: either way it names a goroutine
// that exists or is certain to be made runnable without waiting for anything.
func Wait() {
	if s, _ := pendingStarts.Get().(Start); s != nil {
		<-s
		emptyStarts.Put(s)
	}
	passNetpollGate()
}

// NewStart returns an empty start signal.
func NewStart() Start {
	return emptyStarts.Get().(Start)
}

// Pending records s as pending. Call it just before the act that makes the
// goroutine that will signal s runnable; nothing between the two may block or
// fail.
func (s Start) Pending() {
	pendingStarts.Put(s)
}

// Signal is the first action of the goroutine s was handed to. It signals s,
// then starts an empty goroutine: that goroutine takes this processor's
// runnext slot and moves the goroutine the signal woke, if any, into the
// processor's run queue, from which idle processors can steal it at once.
func (s Start) Signal() {
	s <- struct{}{}
	go evict()
}

func evict() {}
