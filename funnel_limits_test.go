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
	"github.com/stretchr/testify/require"
)

// TestFunnelMultiLimiter_JointAdmissionHoldsBoth is the funnel analogue of
// TestMultiLimiter_JointAdmissionHoldsBoth: an accumulate bound to two cap-1
// limiters holds a permit from each while it runs, so a task needing only A and a
// task needing only B both wait until the accumulate releases. Neither running
// during the hold is the joint-admission proof.
func TestFunnelMultiLimiter_JointAdmissionHoldsBoth(t *testing.T) {
	chk := require.New(t)
	inPool(t, context.Background(), func(ctx context.Context) {
		wave := streampool.NewWave(ctx)

		a := streampool.NewSemaphore(1)
		b := streampool.NewSemaphore(1)

		started := make(chan struct{})
		release := make(chan struct{})
		var released atomic.Bool
		var ranEarly atomic.Int32
		observe := func(context.Context) error {
			if !released.Load() {
				ranEarly.Add(1)
			}
			return nil
		}
		both := streampool.NewFnFunnel(wave, func() streampool.Accumulator[int] {
			return streampool.NewAccumulator(
				func(context.Context, int, error) (time.Time, error) {
					close(started)
					<-release
					return time.Time{}, nil
				},
				nil,
			)
		}).WithLimits(a, b)
		onlyA := streampool.NewTaskLauncher(observe).WithLimits(a).In(wave)
		onlyB := streampool.NewTaskLauncher(observe).WithLimits(b).In(wave)

		chk.NoError(both.Submit(ctx, 1))
		<-started // the accumulate now holds a permit from A and from B

		var wg sync.WaitGroup
		errs := make(chan error, 2)
		for _, probe := range []streampool.TaskLauncher{onlyA, onlyB} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				errs <- probe.Start(ctx)
			}()
		}
		time.Sleep(50 * time.Millisecond) // every chance for a probe to run if its limiter were free
		released.Store(true)
		close(release)
		wg.Wait()
		close(errs)
		for err := range errs {
			chk.NoError(err)
		}
		chk.NoError(wave.Drain(ctx))

		chk.Zero(ranEarly.Load(), "neither probe may run while the accumulate holds A and B")
	})
}

// TestWeightedFunnel_WeightSerializesAccumulate is the funnel analogue of
// TestWeightedLauncher_WeightSerializesDispatch: with a weighted ceiling of 4 and
// every input weighing 3, at most one accumulate runs at a time. Each input opens
// its own instance under a cap-1 accumulate only if the weigher is honored; a
// mis-wired weight-1 permit would let all three overlap during the hold.
func TestWeightedFunnel_WeightSerializesAccumulate(t *testing.T) {
	chk := require.New(t)
	inPool(t, context.Background(), func(ctx context.Context) {
		wave := streampool.NewWave(ctx)

		wl := streampool.NewWeightedSemaphore(4)
		var live, peak atomic.Int32

		funnel := streampool.NewFnFunnel(wave, func() streampool.Accumulator[int] {
			return streampool.NewAccumulator(
				func(context.Context, int, error) (time.Time, error) {
					n := live.Add(1)
					for { // record the running peak
						p := peak.Load()
						if n <= p || peak.CompareAndSwap(p, n) {
							break
						}
					}
					time.Sleep(20 * time.Millisecond) // hold the permit, inviting overlap
					live.Add(-1)
					return time.Time{}, nil
				},
				nil,
			)
		}).WithWeightLimits(streampool.NewWeightLimiter(wl, func(int) int { return 3 }))

		var wg sync.WaitGroup
		errs := make(chan error, 3)
		for range 3 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				errs <- funnel.Submit(ctx, 0)
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			chk.NoError(err)
		}
		chk.NoError(wave.Drain(ctx))

		chk.Equal(int32(1), peak.Load(), "weight-3 accumulates serialize under ceiling 4: peak concurrency 1")
	})
}
