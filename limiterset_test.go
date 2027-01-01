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

// TestMultiLimiter_JointAdmissionHoldsBoth proves an op bound to two limiters acquires
// BOTH jointly: while a body bound to A+B runs (holding one permit from each cap-1
// limiter), a task needing only A and a task needing only B are both submitted and
// neither body runs until the joint body releases. If the joint body held just one of
// them, the other's task would run during the hold — so neither running is the
// joint-admission proof. (A TrySubmit's false is not that proof: a one-shot try also
// declines on a missed executor handoff, whatever the limiters say.)
func TestMultiLimiter_JointAdmissionHoldsBoth(t *testing.T) {
	chk := require.New(t)
	inScope(t, context.Background(), func(ctx context.Context) {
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
		both := streampool.NewTaskLauncher(func(context.Context) error {
			close(started)
			<-release
			return nil
		}).WithLimits(a, b).In(wave)
		onlyA := streampool.NewTaskLauncher(observe).WithLimits(a).In(wave)
		onlyB := streampool.NewTaskLauncher(observe).WithLimits(b).In(wave)

		chk.NoError(both.Start(ctx))
		<-started // the joint body now holds a permit from A and from B

		// Submit blocks under backpressure, so the two probes run concurrently.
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

		chk.Zero(ranEarly.Load(), "neither probe may run while the joint body holds A and B")
	})
}
