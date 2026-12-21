// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/petenewcomb/streampool"
	"github.com/stretchr/testify/require"
)

// TestGatedFlush_WaitsForPermitThenDropsBarrier proves a flush behind a limiter
// waits for its permit and still completes the wave: the limiter is held by a
// task in another pool, the flush comes due (by the end-of-work sweep, or by a
// deadline while the wave stays open), misses the gate on the scheduler, and
// runs only after the holder releases. The wave reaches Done, so the barrier
// dropped.
func TestGatedFlush_WaitsForPermitThenDropsBarrier(t *testing.T) {
	for name, deadline := range map[string]time.Duration{"sweep": 0, "deadline": 10 * time.Millisecond} {
		t.Run(name, func(t *testing.T) {
			chk := require.New(t)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			lim := streampool.NewSemaphore(1)

			holding := make(chan struct{})
			release := make(chan struct{})
			var released atomic.Bool
			holderDone := make(chan error, 1)
			go func() {
				holderDone <- streampool.WithPool(ctx, func(ctx context.Context) error {
					return streampool.NewTaskLauncher(func(context.Context) error {
						close(holding)
						<-release
						return nil
					}).WithLimits(lim).Start(ctx)
				})
			}()
			<-holding

			inPool(t, ctx, func(ctx context.Context) {
				wave := streampool.NewWave(ctx)
				var flushedEarly atomic.Int32
				var flushed atomic.Int32
				funnel := streampool.NewFnFunnel(wave, func() streampool.Accumulator[int] {
					return streampool.NewAccumulator(
						func(context.Context, int, error) (time.Time, error) {
							if deadline == 0 {
								return time.Time{}, nil
							}
							return time.Now().Add(deadline), nil
						},
						func(context.Context) error {
							if !released.Load() {
								flushedEarly.Add(1)
							}
							flushed.Add(1)
							return nil
						},
					)
				}).WithFlushLimits(lim)
				chk.NoError(funnel.Submit(ctx, 1))

				done := make(chan error, 1)
				if deadline == 0 {
					go func() { done <- wave.Drain(ctx) }() // the sweep force-flushes; the gate misses
				}
				time.Sleep(100 * time.Millisecond) // the flush is due and parked on its gate
				chk.Zero(flushed.Load(), "the flush must not run while the holder keeps the limiter")
				released.Store(true)
				close(release)
				if deadline != 0 {
					go func() { done <- wave.Drain(ctx) }()
				}
				chk.NoError(<-done)
				chk.Zero(flushedEarly.Load())
				chk.Equal(int32(1), flushed.Load())
			})
			chk.NoError(<-holderDone)
		})
	}
}
