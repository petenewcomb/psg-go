// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/petenewcomb/streampool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestFlushDeadline_AfterLoadStops: every instance flushes at its deadline when
// the submits stop and the wave stays open. Nothing but the timer flushes then: no
// later submit, and no end of the wave.
func TestFlushDeadline_AfterLoadStops(t *testing.T) {
	const (
		bursts     = 300
		submitters = 64
		each       = 20
		delay      = 200 * time.Microsecond
		late       = 5 * time.Second // far more than a slow machine needs
	)
	require.NoError(t, streampool.WithPool(context.Background(), func(ctx context.Context) error {
		var made, flushed atomic.Int64
		funnel := streampool.NewMultiFunnel(streampool.NewAccumulatorFactory(func() streampool.Accumulator[int] {
			made.Add(1)
			var due time.Time
			return streampool.FuncAccumulator[int]{
				AccumulateFn: func(context.Context, int, error) (streampool.FlushPlan, error) {
					if due.IsZero() {
						due = time.Now().Add(delay)
					}
					return streampool.FlushAt(due), nil
				},
				FlushFn: func(context.Context) error {
					flushed.Add(1)
					return nil
				},
			}
		})).In(streampool.NewWave(ctx))
		for burst := range bursts {
			var wg sync.WaitGroup
			for range submitters {
				wg.Go(func() {
					for i := range each {
						if err := funnel.Submit(ctx, i); err != nil {
							t.Error(err)
						}
					}
				})
			}
			wg.Wait()
			// The accumulates may still run, and make instances.
			if !assert.Eventually(t, func() bool {
				n := flushed.Load()
				return n > 0 && n == made.Load()
			}, late, delay) {
				t.Fatalf("burst %d: %d of %d instances flushed", burst, flushed.Load(), made.Load())
			}
		}
		return nil
	}))
}
