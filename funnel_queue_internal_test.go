// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sumFunnel makes a funnel on w that adds each instance's sum to sums at its flush.
func sumFunnel(w Wave, sums chan<- int) Funnel[int] {
	return NewFnFunnel(w, func() Accumulator[int] {
		sum := 0
		return FuncAccumulator[int]{
			AccumulateFn: func(_ context.Context, v int, _ error) (time.Time, error) { sum += v; return time.Time{}, nil },
			FlushFn:      func(context.Context) error { sums <- sum; return nil },
		}
	}).WithLimits(NewSemaphore(1))
}

// TestFunnel_OutlivesItsWave: a Funnel value stays usable after its wave has drained
// and the wave's recycle gave its queue to another funnel: each submit ends at the
// wave and does not reach the queue's new owner.
func TestFunnel_OutlivesItsWave(t *testing.T) {
	inPool(t, context.Background(), func(ctx context.Context) {
		sums := make(chan int, 8)
		old := NewWave(ctx)
		f := sumFunnel(old, sums)
		require.NoError(t, f.Submit(ctx, 1))
		require.NoError(t, old.Drain(ctx))
		assert.Equal(t, 1, <-sums)

		for range 20 { // the recycled queue goes to one of these, unless the pool drops it
			w := NewWave(ctx)
			g := sumFunnel(w, sums)
			require.NoError(t, g.Submit(ctx, 10))
			require.ErrorIs(t, f.Submit(ctx, 1), ErrWaveDone)
			ok, err := f.TrySubmit(ctx, time.Time{}, 1)
			assert.False(t, ok)
			require.ErrorIs(t, err, ErrWaveDone)
			p := f.Partition()
			require.ErrorIs(t, p.Submit(ctx, 1), ErrWaveDone)
			require.NoError(t, w.Drain(ctx))
			assert.Equal(t, 10, <-sums)
		}
		late := sumFunnel(old, sums)
		require.ErrorIs(t, late.Submit(ctx, 1), ErrWaveDone, "a funnel made on a drained wave")
		assert.Empty(t, sums)
	})
}
