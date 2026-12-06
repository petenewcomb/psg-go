// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/petenewcomb/streampool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestWithPool_DefaultWave: a dispatch from the pool's ctx with no op.In
// goes to the default wave, and WithPool returns after draining it.
func TestWithPool_DefaultWave(t *testing.T) {
	var ran atomic.Int32
	task := streampool.NewTaskLauncher(func(context.Context) error { ran.Add(1); return nil })
	inPool(t, context.Background(), func(ctx context.Context) {
		for range 3 {
			require.NoError(t, task.Start(ctx))
		}
	})
	assert.Equal(t, int32(3), ran.Load())
}

// TestWithPool_ReturnsUndrainedErrors: a handler error no drain inside fn
// returned comes back from WithPool, joined with fn's own.
func TestWithPool_ReturnsUndrainedErrors(t *testing.T) {
	errHandler := errors.New("handler")
	errFn := errors.New("fn")
	sk := streampool.NewFnSkimmer(func(context.Context, int, error) error { return errHandler })
	err := streampool.WithPool(context.Background(), func(ctx context.Context) error {
		require.NoError(t, sk.Submit(ctx, 1))
		return errFn
	})
	assert.ErrorIs(t, err, errHandler)
	assert.ErrorIs(t, err, errFn)
}

// TestWithPool_CancelFreesQueuedWork: once the pool's ctx is cancelled,
// values whose handlers have not started are freed unrun, and WithPool
// returns the cause.
func TestWithPool_CancelFreesQueuedWork(t *testing.T) {
	cause := errors.New("stop")
	var handled atomic.Int32
	sk := streampool.NewFnSkimmer(func(context.Context, int, error) error { handled.Add(1); return nil })
	base, cancel := context.WithCancelCause(context.Background())
	err := streampool.WithPool(base, func(ctx context.Context) error {
		w := streampool.NewWave(ctx)
		for i := range 5 {
			require.NoError(t, sk.In(w).Submit(ctx, i))
		}
		cancel(cause)
		return nil
	})
	assert.ErrorIs(t, err, cause)
	assert.Less(t, handled.Load(), int32(5), "queued values are freed unrun after the cancel")
}

// TestPoolScope_TopLevelOnly is check 1: only a pool's top level creates
// waves and pumps; a body panics and opens a pool of its own instead.
func TestPoolScope_TopLevelOnly(t *testing.T) {
	assert.Panics(t, func() { streampool.NewWave(context.Background()) }, "no pool")
	var checked atomic.Bool
	body := streampool.NewTaskLauncher(func(ctx context.Context) error {
		assert.Panics(t, func() { streampool.NewWave(ctx) }, "NewWave from a body")
		assert.Panics(t, func() { _ = streampool.Drain(ctx) }, "Drain from a body")
		assert.Panics(t, func() { _, _ = streampool.TrySkim(ctx) }, "TrySkim from a body")
		var inner atomic.Int32
		err := streampool.WithPool(ctx, func(ctx context.Context) error {
			sub := streampool.NewWave(ctx)
			if err := streampool.NewTaskLauncher(func(context.Context) error {
				inner.Add(1)
				return nil
			}).In(sub).Start(ctx); err != nil {
				return err
			}
			return sub.Drain(ctx)
		})
		assert.NoError(t, err)
		assert.Equal(t, int32(1), inner.Load(), "a body's own pool runs its work")
		checked.Store(true)
		return nil
	})
	inPool(t, context.Background(), func(ctx context.Context) {
		require.NoError(t, body.Start(ctx))
	})
	assert.True(t, checked.Load())
}

// TestPoolScope_AnotherPoolsWavePanics is check 2: a body of an inner pool
// may not dispatch into a wave of the outer pool (an upward dispatch); the
// outer body's own ctx may.
func TestPoolScope_AnotherPoolsWavePanics(t *testing.T) {
	var got atomic.Int32
	inPool(t, context.Background(), func(ctx context.Context) {
		outerWave := streampool.NewWave(ctx)
		sink := streampool.NewFnSkimmer(func(context.Context, int, error) error {
			got.Add(1)
			return nil
		}).In(outerWave)
		outer := streampool.NewTaskLauncher(func(outerCtx context.Context) error {
			err := streampool.WithPool(outerCtx, func(ctx context.Context) error {
				sub := streampool.NewWave(ctx)
				if err := streampool.NewTaskLauncher(func(innerCtx context.Context) error {
					assert.Panics(t, func() { _ = sink.Submit(innerCtx, 1) }, "upward from an inner body")
					return nil
				}).In(sub).Start(ctx); err != nil {
					return err
				}
				return sub.Drain(ctx)
			})
			if err != nil {
				return err
			}
			return sink.Submit(outerCtx, 2)
		})
		require.NoError(t, outer.In(outerWave).Start(ctx))
		require.NoError(t, outerWave.Drain(ctx))
	})
	assert.Equal(t, int32(1), got.Load(), "only the outer body's own submit lands")
}

// TestPoolScope_ClosedWave: a top-level dispatch into a closed wave panics;
// a body of the wave still adds to it.
func TestPoolScope_ClosedWave(t *testing.T) {
	var ran atomic.Int32
	inPool(t, context.Background(), func(ctx context.Context) {
		w := streampool.NewWave(ctx)
		release := make(chan struct{})
		child := streampool.NewTaskLauncher(func(context.Context) error { ran.Add(1); return nil })
		parent := streampool.NewTaskLauncher(func(ctx context.Context) error {
			<-release
			return child.Start(ctx)
		})
		require.NoError(t, parent.In(w).Start(ctx))
		w.Close()
		assert.Panics(t, func() { _ = child.In(w).Start(ctx) })
		close(release)
		require.NoError(t, w.Drain(ctx))
	})
	assert.Equal(t, int32(1), ran.Load())
}

// TestPoolScope_DrainClosesEveryWave: the pool's Drain closes every wave,
// and NewWave panics after it starts.
func TestPoolScope_DrainClosesEveryWave(t *testing.T) {
	inPool(t, context.Background(), func(ctx context.Context) {
		w := streampool.NewWave(ctx)
		task := streampool.NewTaskLauncher(func(context.Context) error {
			time.Sleep(10 * time.Millisecond)
			return nil
		})
		require.NoError(t, task.In(w).Start(ctx))
		require.NoError(t, streampool.Drain(ctx))
		assert.Panics(t, func() { streampool.NewWave(ctx) })
	})
}
