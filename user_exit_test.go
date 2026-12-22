// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool_test

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"time"

	streampool "github.com/petenewcomb/streampool"
	"github.com/stretchr/testify/require"
)

// runPool runs fn in a pool of its own and requires that the pool ends.
func runPool(t *testing.T, fn func(ctx context.Context) error) error {
	t.Helper()
	ended := make(chan error, 1)
	go func() { ended <- streampool.WithPool(context.Background(), fn) }()
	select {
	case err := <-ended:
		return err
	case <-time.After(10 * time.Second):
		require.FailNow(t, "the pool does not end")
		return nil
	}
}

// requireLimiterFree requires that a new pool can run a task under l.
func requireLimiterFree(t *testing.T, l streampool.Limiter) {
	t.Helper()
	ran := false
	require.NoError(t, runPool(t, streampool.NewTaskLauncher(func(context.Context) error {
		ran = true
		return nil
	}).WithLimits(l).Start))
	require.True(t, ran)
}

type exitAccumulator struct {
	onAccumulate, onFlush func()
	flushNow              bool
}

func (a exitAccumulator) Accumulate(context.Context, int, error) (time.Time, error) {
	a.onAccumulate()
	if a.flushNow {
		return time.Now().Add(-time.Second), nil
	}
	return time.Time{}, nil
}

func (a exitAccumulator) Flush(context.Context) error {
	a.onFlush()
	return nil
}

// A body that calls runtime.Goexit ends only itself: its pool reports it and
// ends without a cancellation, and its permit goes back.
func TestGoexit_EndsOnlyTheBody(t *testing.T) {
	nop := func() {}
	task := func(body func(context.Context)) func(context.Context, streampool.Limiter) error {
		return func(ctx context.Context, l streampool.Limiter) error {
			return streampool.NewTaskLauncher(func(ctx context.Context) error {
				body(ctx)
				return nil
			}).WithLimits(l).Start(ctx)
		}
	}
	funnel := func(factory func(), acc exitAccumulator) func(context.Context, streampool.Limiter) error {
		return func(ctx context.Context, l streampool.Limiter) error {
			f := streampool.NewFnFunnel(streampool.NewWave(ctx), func() streampool.Accumulator[int] {
				factory()
				return acc
			}).WithLimits(l)
			return f.Submit(ctx, 1)
		}
	}
	for name, tc := range map[string]struct {
		submit func(context.Context, streampool.Limiter) error
		want   error
	}{
		"task": {task(func(context.Context) { runtime.Goexit() }), streampool.ErrTaskPanicked},
		"fn of an inner pool": {task(func(ctx context.Context) {
			_ = streampool.WithPool(ctx, func(context.Context) error {
				runtime.Goexit()
				return nil
			})
		}), streampool.ErrTaskPanicked},
		"accumulate":      {funnel(nop, exitAccumulator{runtime.Goexit, nop, false}), streampool.ErrFunnelPanicked},
		"flush":           {funnel(nop, exitAccumulator{nop, runtime.Goexit, false}), streampool.ErrFunnelFlushPanicked},
		"immediate flush": {funnel(nop, exitAccumulator{nop, runtime.Goexit, true}), streampool.ErrFunnelFlushPanicked},
		"factory":         {funnel(runtime.Goexit, exitAccumulator{nop, nop, false}), streampool.ErrFunnelFactoryPanicked},
	} {
		t.Run(name, func(t *testing.T) {
			l := streampool.NewSemaphore(1)
			var ctxErr error
			err := runPool(t, func(ctx context.Context) error {
				err := tc.submit(ctx, l)
				ctxErr = ctx.Err()
				return err
			})
			require.ErrorIs(t, err, tc.want)
			require.NoError(t, ctxErr)
			requireLimiterFree(t, l)
		})
	}
}

func TestGoexit_InAFollowUpOnAWorker(t *testing.T) {
	require.NoError(t, runPool(t, func(ctx context.Context) error {
		gate := make(chan struct{})
		defer close(gate)
		return streampool.WithFlow(ctx, streampool.NewTaskLauncher(func(context.Context) error {
			<-gate
			return nil
		}).Start, streampool.FlowFollowUpFn(func(context.Context) error {
			runtime.Goexit()
			return nil
		}))
	}))
}

// A follow-up that panics does not keep the others from running.
//
//nolint:contextcheck // a held or pinned context is a root of its own
func TestFollowUpPanic_TheOthersRun(t *testing.T) {
	const boom = "boom"
	errOther := errors.New("other")
	ran := 0
	opts := []streampool.FlowOption{
		streampool.FlowFollowUpFn(func(context.Context) error { ran++; return errOther }),
		streampool.FlowFollowUpFn(func(context.Context) error { panic(boom) }),
		streampool.FlowFollowUpFn(func(context.Context) error { ran++; return nil }),
	}
	bg := context.Background()
	t.Run("WithFlow", func(t *testing.T) {
		ran = 0
		require.PanicsWithValue(t, boom, func() {
			_ = streampool.WithFlow(bg, func(context.Context) error { return nil }, opts...)
		})
		require.Equal(t, 2, ran)
	})
	t.Run("HoldFlow", func(t *testing.T) {
		ran = 0
		var held context.Context
		var cancel context.CancelCauseFunc
		require.NoError(t, streampool.WithFlow(bg, func(ctx context.Context) error {
			held, cancel = streampool.HoldFlow(ctx)
			return nil
		}, opts...))
		require.PanicsWithValue(t, boom, func() { cancel(nil) })
		require.Equal(t, 2, ran)
		require.ErrorIs(t, context.Cause(held), errOther)
	})
	t.Run("PinFlow", func(t *testing.T) {
		ran = 0
		var pinned context.Context
		require.NoError(t, streampool.WithFlow(bg, func(ctx context.Context) error {
			pinned = streampool.PinFlow(ctx)
			return nil
		}, opts...))
		require.PanicsWithValue(t, boom, func() { _ = streampool.UnpinFlow(pinned) })
		require.Equal(t, 2, ran)
	})
}

// A weigh function that panics leaves nothing behind in the pool.
func TestWeighPanic_ThePoolEnds(t *testing.T) {
	wl := streampool.NewWeightLimiter(streampool.NewWeightedSemaphore(5), func(int) int { panic("weigh") })
	handle := func(context.Context, int, error) error { return nil }
	for name, submit := range map[string]func(context.Context) error{
		"launcher": func(ctx context.Context) error {
			return streampool.NewFnLauncher(handle).WithWeightLimits(wl).Submit(ctx, 1)
		},
		"skimmer": func(ctx context.Context) error {
			return streampool.NewFnSkimmer(handle).WithWeightLimits(wl).Submit(ctx, 1)
		},
		"funnel": func(ctx context.Context) error {
			f := streampool.NewFnFunnel(streampool.NewWave(ctx), func() streampool.Accumulator[int] {
				return exitAccumulator{}
			}).WithWeightLimits(wl)
			return f.Submit(ctx, 1)
		},
	} {
		t.Run(name, func(t *testing.T) {
			require.NoError(t, runPool(t, func(ctx context.Context) error {
				require.PanicsWithValue(t, "weigh", func() { _ = submit(ctx) })
				return nil
			}))
		})
	}
}

// A submit runs handlers while it waits. If one of them panics, the submit's
// own work is dropped, with its place at the limiter.
func TestHandlerPanic_InsideASubmit(t *testing.T) {
	const boom = "boom"
	bad := streampool.NewFnSkimmer(func(context.Context, int, error) error { panic(boom) })
	nop := streampool.NewTaskLauncher(func(context.Context) error { return nil })
	t.Run("before it starts", func(t *testing.T) {
		require.NoError(t, runPool(t, func(ctx context.Context) error {
			require.NoError(t, bad.Submit(ctx, 1))
			require.PanicsWithValue(t, boom, func() { _ = nop.Start(ctx) })
			return nil
		}))
	})
	t.Run("try", func(t *testing.T) {
		require.NoError(t, runPool(t, func(ctx context.Context) error {
			require.NoError(t, bad.Submit(ctx, 1))
			require.PanicsWithValue(t, boom, func() { _, _ = nop.TryStart(ctx, time.Now().Add(time.Hour)) })
			return nil
		}))
	})
	t.Run("while it waits for a permit", func(t *testing.T) {
		l := streampool.NewSemaphore(1)
		release := holdLimiter(t, l)
		require.NoError(t, runPool(t, func(ctx context.Context) error {
			require.NoError(t, streampool.NewTaskLauncher(func(ctx context.Context) error {
				time.Sleep(10 * time.Millisecond)
				return bad.Submit(ctx, 1)
			}).Start(ctx))
			require.PanicsWithValue(t, boom, func() { _ = nop.WithLimits(l).Start(ctx) })
			release()
			return nil
		}))
		requireLimiterFree(t, l)
	})
}
