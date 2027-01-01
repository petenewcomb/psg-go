// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

//go:build linux

package sim

import (
	"os"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// The SelfTime kind mix where a kernel timer exists.
const (
	defaultSpinProb   = 0.6
	defaultKernelProb = 0.3
	defaultSleepProb  = 0.1
)

var defaultKindProbs = map[SelfTimeKind]float64{
	SelfTimeSpin:   defaultSpinProb,
	SelfTimeKernel: defaultKernelProb,
	SelfTimeSleep:  defaultSleepProb,
}

// kernelTimers holds the descriptors that no wait is using. It is a plain
// free list, not a sync.Pool: a GC empties a sync.Pool, and the waits after it
// would then each create a descriptor inside their measured time.
var kernelTimers struct {
	mu   sync.Mutex
	free []*os.File
}

func newKernelTimer() *os.File {
	fd, err := unix.TimerfdCreate(unix.CLOCK_MONOTONIC, unix.TFD_NONBLOCK|unix.TFD_CLOEXEC)
	if err != nil {
		panic("timerfd_create: " + err.Error())
	}
	return os.NewFile(uintptr(fd), "timerfd") //nolint:gosec // G115: a descriptor is a small non-negative int
}

func getKernelTimer() *os.File {
	kernelTimers.mu.Lock()
	if n := len(kernelTimers.free); n > 0 {
		f := kernelTimers.free[n-1]
		kernelTimers.free = kernelTimers.free[:n-1]
		kernelTimers.mu.Unlock()
		return f
	}
	kernelTimers.mu.Unlock()
	return newKernelTimer()
}

func putKernelTimer(f *os.File) {
	kernelTimers.mu.Lock()
	kernelTimers.free = append(kernelTimers.free, f)
	kernelTimers.mu.Unlock()
}

// kernelWait blocks in a read on a kernel high-resolution timer, so the wake
// comes through the runtime's poller, the path a socket read takes.
func kernelWait(d time.Duration) {
	if d <= 0 {
		d = 1 // a zero value would disarm the timer and the read would never return
	}
	f := getKernelTimer()
	spec := unix.ItimerSpec{Value: unix.NsecToTimespec(d.Nanoseconds())}
	fd := int(f.Fd()) //nolint:gosec // G115: a descriptor fits an int
	if err := unix.TimerfdSettime(fd, 0, &spec, nil); err != nil {
		panic("timerfd_settime: " + err.Error())
	}
	var expirations [8]byte
	if _, err := f.Read(expirations[:]); err != nil {
		panic("timerfd read: " + err.Error())
	}
	putKernelTimer(f)
}
