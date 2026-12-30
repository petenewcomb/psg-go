// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/petenewcomb/streampool"
)

// TestSkimOrder_OnePumpThatLeavesOften pins the order of the values that one
// funnel instance submits to a skimmer, when one goroutine pumps:
// the order of the submits. The pump helps while it waits for permits, so it
// often stops just as a value reaches it.
func TestSkimOrder_OnePumpThatLeavesOften(t *testing.T) {
	const values, starts = 200, 200
	for range 20 {
		var got []int
		require.NoError(t, streampool.WithPool(context.Background(), func(ctx context.Context) error {
			sink := streampool.NewFnSkimmer(func(_ context.Context, v int, _ error) error {
				got = append(got, v)
				return nil
			})
			wave := streampool.NewWave(ctx)
			source := streampool.NewMultiFunnel(streampool.NewAccumulatorFactory(func() streampool.Accumulator[int] {
				return streampool.FuncAccumulator[int]{
					AccumulateFn: func(ctx context.Context, n int, _ error) (streampool.FlushPlan, error) {
						for i := range n {
							if err := sink.Submit(ctx, i); err != nil {
								return streampool.FlushPlan{}, err
							}
						}
						return streampool.FlushAtClose(), nil
					},
				}
			})).In(wave)
			if err := source.Submit(ctx, values); err != nil {
				return err
			}
			busy := streampool.NewTaskLauncher(func(context.Context) error {
				time.Sleep(5 * time.Microsecond)
				return nil
			}).WithLimits(streampool.NewSemaphore(1))
			for range starts {
				if err := busy.Start(ctx); err != nil {
					return err
				}
			}
			wave.Close()
			return streampool.Drain(ctx)
		}))
		require.Len(t, got, values)
		require.IsIncreasing(t, got)
	}
}

// TestSkimOrder_Handler pins the order of the values that one skim handler
// submits, when one goroutine pumps: the order of the submits, also when the gate
// closes and opens meanwhile, and for a skimmer bound to another wave of the pool.
func TestSkimOrder_Handler(t *testing.T) {
	const values = 20
	for _, bound := range []bool{false, true} {
		t.Run(fmt.Sprintf("bound=%v", bound), func(t *testing.T) {
			for range 300 {
				var got []int
				require.NoError(t, streampool.WithPool(context.Background(), func(ctx context.Context) error {
					sink := streampool.NewFnSkimmer(func(_ context.Context, v int, _ error) error {
						got = append(got, v)
						return nil
					})
					if bound {
						sink = sink.In(streampool.NewWave(ctx))
					}
					source := streampool.NewFnSkimmer(func(ctx context.Context, n int, _ error) error {
						for i := range n {
							if err := sink.Submit(ctx, i); err != nil {
								return err
							}
						}
						return nil
					})
					if err := source.Submit(ctx, values); err != nil {
						return err
					}
					// The handler runs before Drain closes the bound wave.
					if err := streampool.TrySkimAll(ctx); err != nil {
						return err
					}
					return streampool.Drain(ctx)
				}))
				require.Len(t, got, values)
				require.IsIncreasing(t, got)
			}
		})
	}
}
