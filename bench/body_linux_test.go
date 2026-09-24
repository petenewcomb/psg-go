// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

//go:build linux

package bench

import (
	"os"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// The kernel body ends on an outside event: it arms a one-shot kernel timer
// (timerfd) for the nominal duration and blocks in a read on it. The expiry
// is a kernel high-resolution timer and the wake comes through the runtime's
// poller, the path a socket read takes; nothing in the process keeps a
// schedule or spins. On a machine with many processors, short waits through
// the poller carry a tail of their own, the same for every system under test
// (docs/plan/bench-body-fidelity.md).
func init() {
	bodies = append(bodies, body{name: "kernel", run: kernelWait})
}

// kernelTimers pools the descriptors: a body takes one for its wait.
var kernelTimers = sync.Pool{New: func() any {
	fd, err := unix.TimerfdCreate(unix.CLOCK_MONOTONIC, unix.TFD_NONBLOCK|unix.TFD_CLOEXEC)
	if err != nil {
		panic("timerfd_create: " + err.Error())
	}
	return os.NewFile(uintptr(fd), "timerfd") //nolint:gosec // G115: a descriptor is a small non-negative int
}}

func kernelWait(nominal time.Duration) {
	if nominal <= 0 {
		nominal = 1 // a zero value would disarm the timer and the read would never return
	}
	f := kernelTimers.Get().(*os.File)
	spec := unix.ItimerSpec{Value: unix.NsecToTimespec(nominal.Nanoseconds())}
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
