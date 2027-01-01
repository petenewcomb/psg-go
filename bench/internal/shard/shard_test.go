// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package shard_test

import (
	"runtime"
	"sync"
	"testing"

	"github.com/petenewcomb/streampool/bench/internal/shard"
	"github.com/stretchr/testify/require"
)

// TestSet_ConcurrentUpdatesSumExactly: every acquisition is counted, and the
// copies, combined, hold every update.
func TestSet_ConcurrentUpdatesSumExactly(t *testing.T) {
	s := shard.New[uint64](8)
	const goroutines, each = 16, 10000
	var wg sync.WaitGroup
	for range goroutines {
		wg.Go(func() {
			for range each {
				h := s.Acquire()
				*h.Value()++
				h.Release()
			}
		})
	}
	wg.Wait()
	var sum uint64
	for i := range s.Len() {
		h := s.Shard(i)
		sum += *h.Value()
		h.Release()
	}
	require.Equal(t, uint64(goroutines*each), sum)
	acquired, contended := s.Counts()
	require.Equal(t, uint64(goroutines*each), acquired)
	require.LessOrEqual(t, contended, acquired)
}

// TestSet_ContentionIsCounted: an acquisition that finds its shard held
// counts one contention. Whether the acquirer reaches the lock before the
// holder lets go is up to the scheduler, so the test holds and lets go until
// it does; every acquisition that did not wait counts nothing.
func TestSet_ContentionIsCounted(t *testing.T) {
	s := shard.New[int](1)
	for range 10000 {
		h := s.Shard(0)
		done := make(chan struct{})
		go func() {
			g := s.Acquire()
			g.Release()
			close(done)
		}()
		runtime.Gosched()
		h.Release()
		<-done
		if acquired, contended := s.Counts(); contended > 0 {
			require.LessOrEqual(t, contended, acquired)
			return
		}
	}
	t.Fatal("no acquisition ever found the shard held")
}

// TestSet_AcquireDoesNotAllocate pins the recording path: no allocation.
func TestSet_AcquireDoesNotAllocate(t *testing.T) {
	s := shard.New[int](4)
	require.Zero(t, testing.AllocsPerRun(1000, func() {
		h := s.Acquire()
		*h.Value()++
		h.Release()
	}))
}
