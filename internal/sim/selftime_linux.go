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

// kernelTimers pools the descriptors: a body takes one for its wait.
var kernelTimers = sync.Pool{New: func() any {
	fd, err := unix.TimerfdCreate(unix.CLOCK_MONOTONIC, unix.TFD_NONBLOCK|unix.TFD_CLOEXEC)
	if err != nil {
		panic("timerfd_create: " + err.Error())
	}
	return os.NewFile(uintptr(fd), "timerfd") //nolint:gosec // G115: a descriptor is a small non-negative int
}}

// kernelWait blocks in a read on a kernel high-resolution timer, so the wake
// comes through the runtime's poller, the path a socket read takes.
func kernelWait(d time.Duration) {
	if d <= 0 {
		d = 1 // a zero value would disarm the timer and the read would never return
	}
	f := kernelTimers.Get().(*os.File)
	spec := unix.ItimerSpec{Value: unix.NsecToTimespec(d.Nanoseconds())}
	fd := int(f.Fd()) //nolint:gosec // G115: a descriptor fits an int
	if err := unix.TimerfdSettime(fd, 0, &spec, nil); err != nil {
		panic("timerfd_settime: " + err.Error())
	}
	var expirations [8]byte
	if _, err := f.Read(expirations[:]); err != nil {
		panic("timerfd read: " + err.Error())
	}
	kernelTimers.Put(f)
}
