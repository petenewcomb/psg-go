// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

//go:build unix && !linux

package pacer

import "os"

// canary is the netpoll canary's descriptor on Unix systems other than
// Linux: a pipe, which os.Pipe makes non-blocking and registers with netpoll.
// At most one arm is outstanding, so the pipe never fills.
type canary struct {
	r, w *os.File
	buf  [1]byte
}

var pipeOne = [1]byte{1}

func openCanary() (*canary, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	return &canary{r: r, w: w}, nil
}

func (c *canary) ready() {
	if _, err := c.w.Write(pipeOne[:]); err != nil {
		panic(err)
	}
}

// wait blocks through netpoll until the descriptor is ready, and consumes
// the arm.
func (c *canary) wait() error {
	_, err := c.r.Read(c.buf[:])
	return err
}
