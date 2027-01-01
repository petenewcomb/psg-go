// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package nbcq

import (
	"testing"
	"unsafe"

	"github.com/stretchr/testify/require"
)

// TestQueue_HeadAndTailHaveCacheLinesOfTheirOwn: Head and Tail are each in
// the first line of an aligned pair of cache lines that holds nothing else.
// The starts rest on the allocator, which gives an object of such a size at
// a multiple of that size.
func TestQueue_HeadAndTailHaveCacheLinesOfTheirOwn(t *testing.T) {
	if cacheLine < pointerSize {
		t.Skipf("a pointer (%d bytes) does not fit in one cache line (%d)", pointerSize, cacheLine)
	}
	require.Equal(t, pointerSize, unsafe.Sizeof(atomicPointer[int]{}))
	require.Equal(t, endSize, unsafe.Sizeof(end[int]{}))

	for range 100 {
		var q Queue[int]
		q.Init()
		//nolint:gosec // unsafe calls have been audited
		head, tail := uintptr(unsafe.Pointer(q.head)), uintptr(unsafe.Pointer(q.tail))
		require.Zero(t, head%endSize, "Head starts an aligned pair of lines")
		require.Zero(t, tail%endSize, "Tail starts an aligned pair of lines")
	}
}
