// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

//go:build race

package sim

import (
	"sync/atomic"
	"unsafe"
)

// The race detector stamps each access with a short logical clock. When the
// clocks run out it clears its shadow memory, the record of all accesses, with
// one mmap call. Every goroutine that reaches an instrumented operation stops
// meanwhile: about 200 ms in a plan with 30,000 goroutines. The detector does
// not tell the runtime, but the shadow of every variable is then zero.

// raceClearsKnown says that raceClears counts.
const raceClearsKnown = true

// clearMark is written after each clear, so its shadow is zero only after the next.
var (
	clearMark  = new(atomic.Int64)
	clearCount atomic.Int64
)

// raceClears returns the number of times that a call found the shadow cleared: if
// it differs between two calls, there was a clear between them.
func raceClears() int64 {
	if markCleared() {
		// Counted before it is marked: a call that finds the new mark then also
		// finds the new count.
		clearCount.Add(1)
		clearMark.Add(1)
	}
	return clearCount.Load()
}

// markCleared reports whether the shadow of clearMark is zero. Eight bytes of
// memory have four cells of shadow, of four bytes each, at the address that
// MemToShadow computes in the detector's tsan_platform.h.
//
//go:norace
//go:nocheckptr
func markCleared() bool {
	const (
		shadowBase = 0x200000000000
		scale      = 2
	)
	addr := uintptr(unsafe.Pointer(clearMark))*scale + shadowBase //nolint:gosec // only read
	cells := *(**[4]uint32)(unsafe.Pointer(&addr))                //nolint:gosec // only read
	return cells[0]|cells[1]|cells[2]|cells[3] == 0
}
