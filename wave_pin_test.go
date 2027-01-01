// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool_test

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/petenewcomb/streampool"
	"github.com/stretchr/testify/require"
)

// A drain waits for a pin, and runs what is submitted meanwhile, from any goroutine and to
// any op.
func TestWavePin_HoldsUpTheDrain(t *testing.T) {
	var ran, flushed atomic.Int32
	add := func(context.Context, int, error) error { ran.Add(1); return nil }
	require.NoError(t, runInScope(t, func(ctx context.Context) error {
		w, other := streampool.NewWave(ctx), streampool.NewWave(ctx)
		f := streampool.NewFunnel(factoryOf(func(context.Context, int) (streampool.FlushPlan, error) {
			return streampool.FlushAtClose(), nil
		}, func(context.Context) error { flushed.Add(1); return nil })).In(w)
		all := func(ctx context.Context) error {
			return errors.Join(
				f.Submit(ctx, 1),
				streampool.NewFnLauncher(add).In(w).Submit(ctx, 1),
				streampool.NewFnSkimmer(add).In(w).Submit(ctx, 1))
		}
		require.NoError(t, w.Pin())
		w.Close()
		done := make(chan error, 1)
		require.NoError(t, streampool.NewTaskLauncher(func(ctx context.Context) error {
			defer w.Unpin()
			time.Sleep(10 * time.Millisecond) // w is closed and has no work
			for i := range 3 {
				if err := f.Submit(ctx, 1); err != nil { // nothing else that would start the flush
					return err
				}
				for flushed.Load() != int32(i)+1 { //nolint:gosec // small
					time.Sleep(100 * time.Microsecond)
				}
			}
			go func() { done <- all(context.Background()) }() //nolint:gosec,contextcheck // a plain goroutine
			return errors.Join(<-done, all(ctx))
		}).In(other).Start(ctx))
		require.NoError(t, w.Drain(ctx))
		require.EqualValues(t, 4, ran.Load())
		require.GreaterOrEqual(t, flushed.Load(), int32(4))
		require.ErrorIs(t, all(ctx), streampool.ErrWaveDone)
		require.ErrorIs(t, w.Pin(), streampool.ErrWaveDone)
		return nil
	}))
}

func TestWavePin_Counts(t *testing.T) {
	const want = "streampool: Unpin of a wave without a pin"
	require.NoError(t, runInScope(t, func(ctx context.Context) error {
		w := streampool.NewWave(ctx)
		require.PanicsWithValue(t, want, w.Unpin)
		require.NoError(t, w.Pin())
		require.NoError(t, w.Pin())
		w.Unpin()
		w.Close()
		require.NoError(t, streampool.NewTaskLauncher(nothing).In(w).Start(ctx))
		w.Unpin()
		require.NoError(t, w.Drain(ctx))
		require.PanicsWithValue(t, want, w.Unpin)
		return nil
	}))
}

// The example of Pin: what a follow-up submits is in time, wherever the flow ends.
func TestWavePin_ForAFollowUp(t *testing.T) {
	for i := range 500 {
		require.NoError(t, runInScope(t, func(ctx context.Context) error {
			w := streampool.NewWave(ctx)
			handled := false
			done := streampool.NewFnSkimmer(func(context.Context, int, error) error { handled = true; return nil })
			require.NoError(t, w.Pin())
			require.NoError(t, streampool.WithFlow(ctx, func(ctx context.Context) error {
				err := streampool.NewTaskLauncher(nothing).In([]streampool.Wave{w, streampool.NewWave(ctx)}[i%2]).Start(ctx)
				for range i % 20 * 10 {
					runtime.Gosched()
				}
				return err
			},
				streampool.FlowFollowUpFn(func(context.Context) error { w.Unpin(); return nil }),
				streampool.FlowFollowUpFn(func(ctx context.Context) error { return done.In(w).Submit(ctx, 1) })))
			require.NoError(t, w.Drain(ctx))
			require.True(t, handled)
			return nil
		}))
	}
}

// Submits and pins from plain goroutines race with the end of the wave. What is accepted
// runs before the drain returns.
//
//nolint:contextcheck // one of them has no context of the scope on purpose
func TestWave_SubmitsRaceWithItsEnd(t *testing.T) {
	for i := range 500 {
		var accepted, ran atomic.Int32
		require.NoError(t, runInScope(t, func(ctx context.Context) error {
			w := streampool.NewWave(ctx)
			task := streampool.NewTaskLauncher(func(context.Context) error { ran.Add(1); return nil }).In(w)
			var wg sync.WaitGroup
			defer wg.Wait()
			try := func(submit func() error) {
				wg.Go(func() {
					for range i % 25 * 4 {
						runtime.Gosched()
					}
					for range 300 { // without an end, the wave might never be done
						switch err := submit(); {
						case err == nil:
							accepted.Add(1)
						case errors.Is(err, streampool.ErrWaveDone):
							return
						default:
							t.Error(err)
							return
						}
					}
				})
			}
			try(func() error { return task.Start(ctx) })
			try(func() error { return task.Start(context.Background()) })
			try(func() error {
				if err := w.Pin(); err != nil {
					return err
				}
				defer w.Unpin()
				return task.Start(ctx)
			})
			err := w.Drain(ctx)
			n := ran.Load()
			wg.Wait()
			require.Equal(t, accepted.Load(), n)
			return err
		}))
	}
}

// A scope whose context is cancelled still waits for a pin.
func TestWavePin_CancelledScope(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	unpinned := make(chan struct{})
	_ = streampool.Run(ctx, func(ctx context.Context) error {
		w := streampool.NewWave(ctx)
		require.NoError(t, w.Pin())
		cancel()
		time.AfterFunc(20*time.Millisecond, func() { close(unpinned); w.Unpin() })
		return nil
	})
	select {
	case <-unpinned:
	default:
		t.Error("the scope did not wait")
	}
}
