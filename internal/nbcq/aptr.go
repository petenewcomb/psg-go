// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package nbcq

import (
	"fmt"
	"os"
	"runtime"
	"strconv"
	"sync/atomic"
	"unsafe"

	"github.com/petenewcomb/atomic128-go"
	"github.com/petenewcomb/streampool/internal/gomaxprocs"
)

func init() {
	if s := os.Getenv("PSGNATIVEA128"); s != "" {
		v, err := strconv.ParseBool(s)
		if err != nil {
			panic(fmt.Sprintf("Invalid value %q for PSGNATIVEA128; must be one accepted by strconv.ParseBool", s))
		}
		if !v {
			atomic128.DisableNative()
		} else if !atomic128.HasNative() {
			panic(fmt.Sprintf("PSGNATIVEA128 explicitly set to %q but platform not supported", s))
		}
	}
	if s := os.Getenv("PSGSPINLOOKS"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 {
			panic(fmt.Sprintf("Invalid value %q for PSGSPINLOOKS; must be an integer of 1 or more", s))
		}
		spinLooks = n
	}
}

// atomicPointer holds a pointer[T], an address and a count, that is read and
// swapped as one value.
//
// A write has two steps: it changes a128, then it writes np. Between the two
// steps the two words name different nodes. The type keeps one rule:
//
//	No write is made on a pair before the np write of that pair is done.
//
// The rule is necessary because np has no count. An address can be in a
// pointer more than one time, because nodes are used again, and a compare of
// np with an address cannot tell those times apart. If a writer B changed
// a128 between the two steps of a writer A, a later return of an address
// could let the np write of A succeed after that of B. The two words would
// then name different nodes with no write in progress, and no Load would
// return.
//
// Load does not keep the rule. It reads np before a128, so it can return a
// pair before the np write of that pair, if the address of the pair was in
// the pointer at the time of the np read.
//
// CompareAndSwap keeps the rule: it changes a128 only after it read np as
// the address of the old pair. To see that this is sufficient, take the
// changes of a128 in their order, and let each earlier write be done before
// the change that came after it. Let W be the write that put in (P, n), over
// a pair with the address O. While a128 holds (P, n), only W writes np: np
// is O until the np write of W, and P after it. A write A on (P, n) got the
// pair from Load, thus after W put it in, and a128 holds the pair until A
// changes it. So A read np while a128 held (P, n), and it read P. If O and P
// differ, W was done before A changed a128. If they are the same address, W
// had no np write to make. In both cases the same is true for the next
// change. Thus one write at most is between its two steps, np has the
// address of the old pair when a write comes to its np write, and that write
// cannot fail.
//
// The part of the callers:
//
//   - The old pair of a CompareAndSwap is a pair that Load returned.
//   - No write puts in a pair that the pointer held before: a write gives a
//     new count, or the same count with a different address.
//   - Store makes its two writes without a check. Its caller is the only
//     writer of the pointer for the time of the call.
type atomicPointer[T any] struct {
	// ap is the source of truth for the held pointer[T]
	a128 atomic128.Uint128

	// ptr is used to ensure that a reference to the node[T] is not lost due to
	// it being stored in the a128 word as a uint64 and therefore opaque to the
	// garbage collector
	np atomic.Pointer[node[T]]
}

// pointerSize is the size of an atomicPointer. The size of a generic type is
// not a constant, so it is taken from the same fields with a plain pointer.
const pointerSize = unsafe.Sizeof(struct {
	a128 atomic128.Uint128
	np   unsafe.Pointer
}{})

// Store puts in val. The caller must be the only writer of the pointer for
// the time of the call.
func (ap *atomicPointer[T]) Store(val pointer[T]) {
	ap.a128.Store(asPair(val))
	ap.np.Store(val.ptr)
}

// spinLooks is how many times Load looks, at its start and again after each
// yield, before it yields to a writer that has not finished. The environment
// variable PSGSPINLOOKS sets it. The default is the least value that showed
// no slowdown in the skim cells of the Dispatch benchmark from 1 to 88
// processors on amd64; fewer looks were slower at 8 processors and more.
var spinLooks = 64

// Load returns the held pair. The np write of that pair can be not done.
func (ap *atomicPointer[T]) Load() pointer[T] {
	spin := spinLooks
	for looks := 1; ; looks++ {
		// Load the ptr from np first, so that we can be sure that if it
		// matches, the uintptr value we retrieve from a128 is still valid
		ptr := ap.np.Load()
		pair := ap.a128.Load()

		//nolint:gosec // unsafe calls have been audited
		if uintptr(unsafe.Pointer(ptr)) == uintptr(pair[0]) {
			return pointer[T]{ptr: ptr, count: pair[1]}
		}
		// A writer is between the two steps of its CompareAndSwap. A writer
		// that is running finishes within a few looks. One that is not
		// running finishes only after a yield: it was preempted, or no other
		// goroutine can run at the same instant.
		if looks == 1 && gomaxprocs.MaxParallelism() == 1 {
			spin = 1 // no parallelism: a spin cannot succeed
		}
		if looks >= spin {
			runtime.Gosched()
			looks = 0 // the writer can be running now: look spin times again
		}
	}
}

// CompareAndSwap puts in new if the pointer holds old and the np write of old
// is done, and reports whether it did. old must be a pair that Load returned.
//
//nolint:gocritic // new shadows predeclared identifier, but follows the pattern in sync.Atomic
func (ap *atomicPointer[T]) CompareAndSwap(old pointer[T], new pointer[T]) bool {
	if ap.np.Load() != old.ptr {
		return false
	}
	if !ap.a128.CompareAndSwap(asPair(old), asPair(new)) {
		return false
	}
	// The np write. Until np has new.ptr, only the reference of this
	// goroutine keeps the node reachable for the garbage collector. A write
	// that keeps the address has no np write to make. A failure shows a
	// write against the rules of the type.
	if old.ptr != new.ptr && !ap.np.CompareAndSwap(old.ptr, new.ptr) {
		panic("nbcq: a write to a pointer overlapped the np write of another")
	}
	return true
}

func asPair[T any](p pointer[T]) [2]uint64 {
	//nolint:gosec // unsafe calls have been audited
	return [2]uint64{uint64(uintptr(unsafe.Pointer(p.ptr))), p.count}
}
