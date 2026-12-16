// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package nbcq

import (
	"math"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/petenewcomb/streampool/internal/gomaxprocs"
	"github.com/stretchr/testify/require"
)

// TestAtomicPointer_LoadYieldsToWriterBetweenSteps: with one processor, a
// Load that finds a writer between the two steps of its CompareAndSwap gives
// the processor to the writer at once, whatever spinLooks is. A Load that
// spins there keeps the processor until the runtime preempts it, 10 ms or
// more.
func TestAtomicPointer_LoadYieldsToWriterBetweenSteps(t *testing.T) {
	before, looksBefore := runtime.GOMAXPROCS(1), spinLooks
	spinLooks = math.MaxInt // a spin of this length does not end before a preemption
	gomaxprocs.Refresh()
	t.Cleanup(func() {
		runtime.GOMAXPROCS(before)
		spinLooks = looksBefore
		gomaxprocs.Refresh()
	})
	fastest := time.Hour
	for range 20 {
		var ap atomicPointer[int]
		a, b := &node[int]{}, &node[int]{}
		old, updated := pointer[int]{ptr: a}, pointer[int]{ptr: b, count: 1}
		ap.Store(old)
		// The writer's first step: the 128-bit word changes, np does not.
		require.True(t, ap.a128.CompareAndSwap(asPair(old), asPair(updated)))
		got := make(chan pointer[int], 1)
		go func() { got <- ap.Load() }()
		start := time.Now()
		runtime.Gosched() // the reader runs and finds the two words unequal
		// The writer's second step.
		require.True(t, ap.np.CompareAndSwap(a, b))
		require.Equal(t, updated, <-got)
		fastest = min(fastest, time.Since(start))
	}
	require.Less(t, fastest, time.Millisecond, "the fastest of 20 reads")
}

// TestAtomicPointer_CompareAndSwapRefusesAPairBeforeItsNPWrite: a writer has
// made the first of its two steps. A swap on the pair that it put in changes
// nothing until the second step.
func TestAtomicPointer_CompareAndSwapRefusesAPairBeforeItsNPWrite(t *testing.T) {
	var ap atomicPointer[int]
	a, b, c := &node[int]{}, &node[int]{}, &node[int]{}
	first, second, third := pointer[int]{ptr: a}, pointer[int]{ptr: b, count: 1}, pointer[int]{ptr: c, count: 2}
	ap.Store(first)
	// The writer's first step: the 128-bit word changes, np does not.
	require.True(t, ap.a128.CompareAndSwap(asPair(first), asPair(second)))

	require.False(t, ap.CompareAndSwap(second, third))
	require.Equal(t, asPair(second), ap.a128.Load())

	// The writer's second step.
	require.True(t, ap.np.CompareAndSwap(a, b))
	require.True(t, ap.CompareAndSwap(second, third))
	require.Equal(t, third, ap.Load())
}

// TestAtomicPointer_SwapThatKeepsTheAddressWritesNoNP: goroutines swap
// between two nodes, and half of the swaps keep the address and change only
// the count. Such a swap has no np write to make. If it made one, a swap of
// a second goroutine that came before that write would make it fail.
func TestAtomicPointer_SwapThatKeepsTheAddressWritesNoNP(t *testing.T) {
	if gomaxprocs.MaxParallelism() == 1 {
		t.Skip("no parallelism: no swap comes between the two steps of another")
	}
	var ap atomicPointer[int]
	nodes := [2]*node[int]{{}, {}}
	ap.Store(pointer[int]{ptr: nodes[0]})

	var stop atomic.Bool
	var panics atomic.Uint64
	var wg sync.WaitGroup
	for g := range runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			defer func() {
				if recover() != nil {
					panics.Add(1)
				}
			}()
			for i := g; !stop.Load(); i++ {
				old := ap.Load()
				next := old.ptr
				if i&1 == 1 {
					next = nodes[0]
					if old.ptr == nodes[0] {
						next = nodes[1]
					}
				}
				ap.CompareAndSwap(old, pointer[int]{ptr: next, count: old.count + 1})
			}
		})
	}
	time.Sleep(300 * time.Millisecond)
	stop.Store(true)
	wg.Wait()
	require.Zero(t, panics.Load(), "goroutines that panicked in a swap")
	require.Equal(t, ap.np.Load(), ap.Load().ptr)
}
