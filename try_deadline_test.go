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

const (
	tryShort = 20 * time.Millisecond
	tryLong  = 20 * time.Second
)

// tryFrom calls try at top level, in a task body and in a skim handler, with a
// wave of the pool that is not done meanwhile.
func tryFrom(t *testing.T, try func(t *testing.T, ctx context.Context, wave streampool.Wave)) {
	t.Helper()
	for where, run := range map[string]func(ctx context.Context, wave streampool.Wave, f streampool.TaskFunc) error{
		"top level": func(ctx context.Context, _ streampool.Wave, f streampool.TaskFunc) error { return f(ctx) },
		"task": func(ctx context.Context, wave streampool.Wave, f streampool.TaskFunc) error {
			return streampool.NewTaskLauncher(f).In(wave).Start(ctx)
		},
		"handler": func(ctx context.Context, wave streampool.Wave, f streampool.TaskFunc) error {
			return streampool.NewFnSkimmer(func(ctx context.Context, _ int, _ error) error {
				return f(ctx)
			}).In(wave).Submit(ctx, 1)
		},
	} {
		t.Run(where, func(t *testing.T) {
			require.NoError(t, streampool.WithPool(context.Background(), func(ctx context.Context) error {
				wave := streampool.NewWave(ctx)
				return run(ctx, wave, func(ctx context.Context) error {
					try(t, ctx, wave)
					return nil
				})
			}))
		})
	}
}

// A try whose limiter is full ends at its deadline, and one whose deadline is
// zero or past ends at once. The work is dropped.
func TestTry_LimiterFull(t *testing.T) {
	tryFrom(t, func(t *testing.T, ctx context.Context, wave streampool.Wave) {
		t.Helper()
		l := streampool.NewSemaphore(1)
		defer holdLimiter(t, l)() //nolint:contextcheck // the holder is another pool
		var ran atomic.Bool
		w := streampool.NewTaskLauncher(func(context.Context) error { ran.Store(true); return nil }).WithLimits(l)
		f := streampool.NewFnFunnel(wave, func() streampool.Accumulator[int] {
			return streampool.NewAccumulator(
				func(context.Context, int, error) (time.Time, error) { ran.Store(true); return time.Time{}, nil },
				func(context.Context) error { return nil })
		}).WithLimits(l)
		for _, try := range []func(time.Time) (bool, error){
			func(d time.Time) (bool, error) { return w.TryStart(ctx, d) },
			func(d time.Time) (bool, error) { return f.TrySubmit(ctx, d, 1) },
		} {
			for _, deadline := range []time.Time{{}, time.Now().Add(-time.Hour)} {
				ok, err := try(deadline)
				require.NoError(t, err)
				require.False(t, ok)
			}
			t0 := time.Now()
			ok, err := try(t0.Add(tryShort))
			require.NoError(t, err)
			require.False(t, ok)
			require.GreaterOrEqual(t, time.Since(t0), tryShort)
		}
		require.False(t, ran.Load())
	})
}

// A try is admitted if the permit comes before its deadline.
func TestTry_PermitComesInTime(t *testing.T) {
	tryFrom(t, func(t *testing.T, ctx context.Context, _ streampool.Wave) {
		t.Helper()
		for _, deadline := range []time.Time{time.Now().Add(tryLong), streampool.Forever} {
			l := streampool.NewSemaphore(1)
			release := holdLimiter(t, l) //nolint:contextcheck // the holder is another pool
			time.AfterFunc(tryShort, release)
			ran := make(chan struct{})
			w := streampool.NewTaskLauncher(func(context.Context) error { close(ran); return nil }).WithLimits(l)
			ok, err := w.TryStart(ctx, deadline)
			require.NoError(t, err)
			require.True(t, ok)
			<-ran
		}
	})
}

// A deadline that has passed still gets one full attempt.
func TestTry_PastDeadlineAttempts(t *testing.T) {
	tryFrom(t, func(t *testing.T, ctx context.Context, _ streampool.Wave) {
		t.Helper()
		ran := make(chan struct{}, 2)
		w := streampool.NewTaskLauncher(func(context.Context) error { ran <- struct{}{}; return nil }).
			WithLimits(streampool.NewSemaphore(2))
		for _, deadline := range []time.Time{{}, time.Now().Add(-time.Hour)} {
			ok, err := w.TryStart(ctx, deadline)
			require.NoError(t, err)
			require.True(t, ok)
		}
		<-ran
		<-ran
	})
}

// A try whose Regulator holds it back ends at its deadline. In a skim handler,
// which may not wait there, the work rests at the gate until then.
func TestTry_RegulatorClosed(t *testing.T) {
	tryFrom(t, func(t *testing.T, ctx context.Context, _ streampool.Wave) {
		t.Helper()
		l := streampool.NewSemaphore(1)
		release := holdLimiter(t, l) //nolint:contextcheck // the holder is another pool
		reg := streampool.NewRegulator()
		saturator := streampool.NewTaskLauncher(streampool.NewTaskLauncher(func(context.Context) error { return nil },
			streampool.RegulatedBy(reg)).WithLimits(l).Start)
		ended := make(chan error, 1)
		go func() { //nolint:gosec,contextcheck // the saturator is another pool
			ended <- streampool.WithPool(context.Background(), func(ctx context.Context) error {
				if err := saturator.Start(ctx); err != nil {
					return err
				}
				return saturator.Start(ctx)
			})
		}()
		require.Eventually(t, func() bool { return streampool.PermitWaiting(reg) == 2 }, 10*time.Second, time.Millisecond)

		ran := make(chan struct{}, 1)
		w := streampool.NewTaskLauncher(func(context.Context) error { ran <- struct{}{}; return nil },
			streampool.RegulatedBy(reg))
		ok, err := w.TryStart(ctx, time.Time{})
		require.NoError(t, err)
		require.False(t, ok)
		ok, err = w.TryStart(ctx, time.Now().Add(tryShort))
		require.NoError(t, err)
		require.Empty(t, ran)
		handler := ok // rests
		time.AfterFunc(tryShort, release)
		ok, err = w.TryStart(ctx, time.Now().Add(tryLong))
		require.NoError(t, err)
		require.True(t, ok)
		<-ran
		if handler {
			<-ran
		}
		require.NoError(t, <-ended)
		require.Equal(t, t.Name() == "TestTry_RegulatorClosed/handler", handler)
	})
}

// A top-level try runs one ready handler after its deadline, and no more.
func TestTry_RunsOneHandlerAfterItsDeadline(t *testing.T) {
	require.NoError(t, streampool.WithPool(context.Background(), func(ctx context.Context) error {
		var handled atomic.Int32
		sk := streampool.NewFnSkimmer(func(context.Context, int, error) error { handled.Add(1); return nil },
			streampool.RegulatedBy(streampool.NewRegulator()))
		submit := make(chan struct{})
		body := streampool.NewTaskLauncher(func(ctx context.Context) error { <-submit; return sk.Submit(ctx, 1) })
		require.NoError(t, body.Start(ctx))
		require.NoError(t, body.Start(ctx))
		close(submit)
		time.Sleep(tryShort) // both values wait
		ran := make(chan struct{}, 1)
		ok, err := streampool.NewTaskLauncher(func(context.Context) error { ran <- struct{}{}; return nil }).
			TryStart(ctx, time.Time{})
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, int32(1), handled.Load())
		<-ran
		return nil
	}))
}
