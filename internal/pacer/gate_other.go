// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

//go:build !unix

package pacer

// passNetpollGate returns at once: the netpoll gate is built only on Unix.
// The Windows design (an overlapped named pipe, which os.NewFile associates
// with the runtime's I/O completion port) is in the design record, not
// built and not tested.
func passNetpollGate() {}
