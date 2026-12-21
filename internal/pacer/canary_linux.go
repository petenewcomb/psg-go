// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

//go:build linux

package pacer

import (
	"encoding/binary"
	"os"

	"golang.org/x/sys/unix"
)

// canary is the netpoll canary's descriptor on Linux: a non-blocking eventfd,
// which os.NewFile registers with netpoll.
type canary struct {
	f   *os.File
	fd  int
	buf [8]byte
}

var eventfdOne = func() (b [8]byte) {
	binary.NativeEndian.PutUint64(b[:], 1)
	return b
}()

func openCanary() (*canary, error) {
	fd, err := unix.Eventfd(0, unix.EFD_NONBLOCK|unix.EFD_CLOEXEC)
	if err != nil {
		return nil, os.NewSyscallError("eventfd", err)
	}
	return &canary{f: os.NewFile(uintptr(fd), "pacer canary"), fd: fd}, nil
}

func (c *canary) ready() {
	if _, err := unix.Write(c.fd, eventfdOne[:]); err != nil {
		panic(os.NewSyscallError("write", err))
	}
}

// wait blocks through netpoll until the descriptor is ready, and consumes
// the arm.
func (c *canary) wait() error {
	_, err := c.f.Read(c.buf[:])
	return err
}
