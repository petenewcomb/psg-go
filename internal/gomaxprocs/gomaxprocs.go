// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

// Package gomaxprocs keeps a cheap, recent copy of GOMAXPROCS. Reading
// GOMAXPROCS from the runtime takes the scheduler's global lock
// (runtime.GOMAXPROCS(0) locks sched.lock), which a hot path cannot afford.
// GOMAXPROCS changes rarely, but it can change at any time: a program can set it,
// and since Go 1.25 the runtime itself updates it, at most once a second, when
// the container's CPU limit changes. A copy at most about a second old serves
// any use whose cost of being briefly wrong is only a little performance.
package gomaxprocs

import (
	"runtime"
	"sync/atomic"
	"time"
)

// refreshPeriod matches the runtime's own pace: sysmon checks for a new CPU
// limit at most once a second (runtime/proc.go, sysmon).
const refreshPeriod = time.Second

var (
	current atomic.Int32 // never 0: seeded at initialization
	used    atomic.Bool  // Current was called since the timer last fired
	armed   atomic.Bool  // the refresh timer is running
)

func init() {
	current.Store(int32(runtime.GOMAXPROCS(0))) //nolint:gosec // G115: GOMAXPROCS fits in int32
}

// Current returns GOMAXPROCS as of at most about a second ago. The first call in
// an idle period reads it from the runtime and starts a timer that refreshes it
// once a second while Current is in use; the timer stops after a second in which
// Current was not called, so an idle process is not woken.
func Current() int {
	if !used.Load() {
		used.Store(true)
	}
	if !armed.Load() && armed.CompareAndSwap(false, true) {
		current.Store(int32(runtime.GOMAXPROCS(0))) //nolint:gosec // G115: GOMAXPROCS fits in int32
		time.AfterFunc(refreshPeriod, refresh)
	}
	return int(current.Load())
}

// MaxParallelism returns how many goroutines can run at the same instant: the
// smaller of Current and the number of logical CPUs the process can use
// ([runtime.NumCPU], fixed at startup). GOMAXPROCS above that number gives
// more processors than can run at once. A CPU quota does not lower it: a quota
// limits processor time, not how many CPUs run at one instant.
func MaxParallelism() int {
	return min(Current(), runtime.NumCPU())
}

// Refresh re-reads GOMAXPROCS now. It is for code that changes GOMAXPROCS and needs
// the change seen at once, such as tests.
func Refresh() {
	current.Store(int32(runtime.GOMAXPROCS(0))) //nolint:gosec // G115: GOMAXPROCS fits in int32
}

func refresh() {
	if used.Swap(false) {
		current.Store(int32(runtime.GOMAXPROCS(0))) //nolint:gosec // G115: GOMAXPROCS fits in int32
		time.AfterFunc(refreshPeriod, refresh)
		return
	}
	armed.Store(false)
}
