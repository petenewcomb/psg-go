// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/petenewcomb/streampool"
)

// A body that pumps holds its permit while a handler runs, and lends it only while
// it waits: no task of another pool that needs the limiter of 1 runs beside a
// handler, and the body's own tasks get the permit when the pump waits.
func TestPump_HoldsPermitsInHandlers(t *testing.T) {
	const tasks = 200
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	lim := streampool.NewSemaphore(1)
	var using, over, handled, ran atomic.Int32
	use := func() {
		if using.Add(1) > 1 {
			over.Add(1)
		}
		time.Sleep(20 * time.Microsecond)
		using.Add(-1)
	}
	other := streampool.NewTaskLauncher(func(context.Context) error { use(); return nil }).WithLimits(lim)
	stop, otherEnded := make(chan struct{}), make(chan error, 1)
	go func() {
		otherEnded <- streampool.WithPool(ctx, func(ctx context.Context) error {
			for {
				select {
				case <-stop:
					return nil
				default:
				}
				if err := other.Start(ctx); err != nil {
					return err
				}
			}
		})
	}()
	body := streampool.NewTaskLauncher(func(ctx context.Context) error {
		return streampool.WithPool(ctx, func(ctx context.Context) error {
			results := streampool.NewFnSkimmer(func(context.Context, int, error) error {
				use()
				handled.Add(1)
				return nil
			})
			submit := func(ctx context.Context, i int, _ error) error { return results.Submit(ctx, i) }
			free := streampool.NewFnLauncher(submit)
			limited := streampool.NewFnLauncher(func(ctx context.Context, i int, _ error) error {
				use()
				ran.Add(1)
				return submit(ctx, i, nil)
			}).WithLimits(lim)
			for i := range tasks {
				if err := free.Submit(ctx, i); err != nil {
					return err
				}
				if _, err := streampool.TrySkim(ctx); err != nil {
					return err
				}
				if err := limited.Submit(ctx, i); err != nil {
					return err
				}
			}
			return streampool.Drain(ctx)
		})
	}).WithLimits(lim)
	require.NoError(t, streampool.WithPool(ctx, body.Start))
	close(stop)
	require.NoError(t, <-otherEnded)
	require.EqualValues(t, tasks, ran.Load())
	require.EqualValues(t, 2*tasks, handled.Load())
	require.Zero(t, over.Load(), "more users at a time than the limit")
}

// A handler that launches a task which needs its pump's permit does not deadlock:
// the submit waits, and the wait lends the permit.
func TestPump_HandlerLaunchesUnderThePumpsLimit(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	const values = 100
	lim := streampool.NewSemaphore(1)
	var ran atomic.Int32
	body := streampool.NewTaskLauncher(func(ctx context.Context) error {
		return streampool.WithPool(ctx, func(ctx context.Context) error {
			limited := streampool.NewTaskLauncher(func(context.Context) error {
				ran.Add(1)
				return nil
			}).WithLimits(lim)
			results := streampool.NewFnSkimmer(func(ctx context.Context, _ int, _ error) error {
				return limited.Start(ctx)
			})
			source := streampool.NewFnLauncher(func(ctx context.Context, i int, _ error) error {
				return results.Submit(ctx, i)
			})
			for i := range values {
				if err := source.Submit(ctx, i); err != nil {
					return err
				}
				if err := limited.Start(ctx); err != nil {
					return err
				}
			}
			return nil
		})
	}).WithLimits(lim)
	require.NoError(t, streampool.WithPool(ctx, func(ctx context.Context) error {
		for range 4 {
			if err := body.Start(ctx); err != nil {
				return err
			}
		}
		return nil
	}))
	require.EqualValues(t, 8*values, ran.Load())
}
