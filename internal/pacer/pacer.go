// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

// Package pacer guards the resources that are intrinsic to the process —
// resources that no limiter can model — by delaying the goroutines that add
// work to it. There is one pacer per process: in prose it is "streampool's
// pacer", to keep it apart from the Go runtime's GC pacer.
//
// Its first part is scheduler pacing. Go's runtime polls the network (netpoll)
// only when a processor runs out of runnable goroutines, or when sysmon finds
// that nobody has polled for 10 ms. Producers that never wait outside the
// process keep every run queue full, so a goroutine whose descriptor is ready
// can wait for sysmon. The netpoll gate delays a goroutine that is about to
// add a runnable goroutine while netpoll is starved; the netpoll canary tells
// the gate when that is.
//
// The design record is docs/plan/intrinsic-resources.md.
package pacer

// Wait returns when the calling goroutine may add a runnable goroutine: it
// waits while the netpoll gate is closed.
func Wait() {
	passNetpollGate()
}
