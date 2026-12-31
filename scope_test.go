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

// TestRun_DefaultWave: a dispatch from the scope's ctx with no op.In
// goes to the default wave, and Run returns after draining it.
func TestRun_DefaultWave(t *testing.T) {
	var ran atomic.Int32
	task := streampool.NewTaskLauncher(func(context.Context) error { ran.Add(1); return nil })
	inScope(t, context.Background(), func(ctx context.Context) {
		for range 3 {
			require.NoError(t, task.Start(ctx))
		}
	})
	assert.Equal(t, int32(3), ran.Load())
}

// TestRun_ReturnsUndrainedErrors: a handler error no drain inside fn
// returned comes back from Run, joined with fn's own.
func TestRun_ReturnsUndrainedErrors(t *testing.T) {
	errHandler := errors.New("handler")
	errFn := errors.New("fn")
	sk := streampool.NewFnSkimmer(func(context.Context, int, error) error { return errHandler })
	err := streampool.Run(context.Background(), func(ctx context.Context) error {
		require.NoError(t, sk.Submit(ctx, 1))
		return errFn
	})
	assert.ErrorIs(t, err, errHandler)
	assert.ErrorIs(t, err, errFn)
}

// TestRun_CancelFreesQueuedWork: once the scope's ctx is cancelled,
// values whose handlers have not started are freed unrun, and Run
// returns the cause.
func TestRun_CancelFreesQueuedWork(t *testing.T) {
	cause := errors.New("stop")
	var handled atomic.Int32
	sk := streampool.NewFnSkimmer(func(context.Context, int, error) error { handled.Add(1); return nil })
	base, cancel := context.WithCancelCause(context.Background())
	err := streampool.Run(base, func(ctx context.Context) error {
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

// TestRun_DefaultWaveSubmitsDoNotBlockEachOther: goroutines that submit
// into the default wave with the scope's ctx share its meta. One that
// waits for a permit must not hold up the submit that frees the permit.
func TestRun_DefaultWaveSubmitsDoNotBlockEachOther(t *testing.T) {
	ended := make(chan error, 1)
	go func() {
		ended <- streampool.Run(context.Background(), func(ctx context.Context) error {
			lim := streampool.NewSemaphore(1)
			held, finish := make(chan struct{}), make(chan struct{})
			holder := streampool.NewTaskLauncher(func(context.Context) error {
				close(held)
				<-finish
				return nil
			}).WithLimits(lim)
			waiter := streampool.NewTaskLauncher(func(context.Context) error { return nil }).WithLimits(lim)
			finisher := streampool.NewTaskLauncher(func(context.Context) error { close(finish); return nil })
			if err := holder.Start(ctx); err != nil {
				return err
			}
			<-held
			waited := make(chan error, 1)
			go func() { waited <- waiter.Start(ctx) }()
			time.Sleep(50 * time.Millisecond) // the waiter is at the limiter
			return errors.Join(finisher.Start(ctx), <-waited)
		})
	}()
	select {
	case err := <-ended:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("a submit that waits for a permit blocks the submit that frees it")
	}
}

// TestRunScope_TopLevelOnly is check 1: only a scope's top level creates
// waves and pumps; a body panics and opens a scope of its own instead.
func TestRunScope_TopLevelOnly(t *testing.T) {
	assert.Panics(t, func() { streampool.NewWave(context.Background()) }, "no scope")
	var checked atomic.Bool
	body := streampool.NewTaskLauncher(func(ctx context.Context) error {
		assert.Panics(t, func() { streampool.NewWave(ctx) }, "NewWave from a body")
		assert.Panics(t, func() { _ = streampool.Drain(ctx) }, "Drain from a body")
		assert.Panics(t, func() { _, _ = streampool.TrySkim(ctx) }, "TrySkim from a body")
		var inner atomic.Int32
		err := streampool.Run(ctx, func(ctx context.Context) error {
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
		assert.Equal(t, int32(1), inner.Load(), "a body's own scope runs its work")
		checked.Store(true)
		return nil
	})
	inScope(t, context.Background(), func(ctx context.Context) {
		require.NoError(t, body.Start(ctx))
	})
	assert.True(t, checked.Load())
}

// TestRunScope_UpwardSubmit: a body of an inner scope submits into a wave of
// the outer scope, two levels up too, directly, as nested work (WORKING_NOTES
// "UPWARD SUBMIT").
func TestRunScope_UpwardSubmit(t *testing.T) {
	var got atomic.Int64
	inScope(t, context.Background(), func(ctx context.Context) {
		outerWave := streampool.NewWave(ctx)
		sink := streampool.NewFnSkimmer(func(_ context.Context, v int, _ error) error {
			got.Add(int64(v))
			return nil
		}).In(outerWave)
		leaf := streampool.NewTaskLauncher(func(ctx context.Context) error {
			return sink.Submit(ctx, 1)
		})
		mid := streampool.NewTaskLauncher(func(ctx context.Context) error {
			return streampool.Run(ctx, func(ctx context.Context) error {
				sub := streampool.NewWave(ctx)
				if err := leaf.In(sub).Start(ctx); err != nil { // one level up
					return err
				}
				deeper := streampool.NewTaskLauncher(func(ctx context.Context) error {
					return streampool.Run(ctx, func(ctx context.Context) error {
						w := streampool.NewWave(ctx)
						if err := leaf.In(w).Start(ctx); err != nil { // two levels up
							return err
						}
						return w.Drain(ctx)
					})
				})
				if err := deeper.In(sub).Start(ctx); err != nil {
					return err
				}
				return sub.Drain(ctx)
			})
		})
		require.NoError(t, mid.In(outerWave).Start(ctx))
		require.NoError(t, outerWave.Drain(ctx))
	})
	assert.Equal(t, int64(2), got.Load())
}

// TestRunScope_UpwardRestOutlivesSubmitterScope: an inner scope's skim
// handlers submit upward while that scope's skim backlog is saturated, so the
// submits rest at the backlog. They leave one by one through the scheduler,
// and the inner scope ends before the last has left. The handlers' Regulator
// has learned the backlog, which keeps the inner scope too, until a later
// submit to that Regulator finds the backlog clear and drops it.
func TestRunScope_UpwardRestOutlivesSubmitterScope(t *testing.T) {
	const n = 1000
	var got atomic.Int32
	reg := streampool.NewRegulator()
	prune := streampool.NewTaskLauncher(func(context.Context) error { return nil }, streampool.RegulatedBy(reg))
	inScope(t, context.Background(), func(ctx context.Context) {
		outerWave := streampool.NewWave(ctx)
		sink := streampool.NewFnSkimmer(func(context.Context, int, error) error {
			got.Add(1)
			return nil
		}).In(outerWave)
		body := streampool.NewTaskLauncher(func(ctx context.Context) error {
			err := streampool.Run(ctx, func(ctx context.Context) error {
				innerWave := streampool.NewWave(ctx)
				relay := streampool.NewFnSkimmer(func(ctx context.Context, v int, _ error) error {
					return sink.Submit(ctx, v)
				}, streampool.RegulatedBy(reg)).In(innerWave)
				// An inner scope's submits do not wait on this scope's backlog, so
				// they fill it while nothing pumps it.
				filled := make(chan error, 1)
				fill := streampool.NewTaskLauncher(func(ctx context.Context) error {
					filled <- streampool.Run(ctx, func(ctx context.Context) error {
						for i := range n {
							if err := relay.Submit(ctx, i); err != nil {
								return err
							}
						}
						return nil
					})
					return nil
				})
				if err := fill.In(innerWave).Start(ctx); err != nil {
					return err
				}
				return <-filled
			})
			assert.NoError(t, err)
			return errors.Join(err, prune.Start(ctx))
		})
		require.NoError(t, body.In(outerWave).Start(ctx))
		require.NoError(t, outerWave.Drain(ctx))
	})
	assert.Equal(t, int32(n), got.Load())
}

// TestRunScope_NonAncestorScopePanics is check 2: a dispatch into a wave of
// a scope that is not the submitter's or an ancestor of it panics.
func TestRunScope_NonAncestorScopePanics(t *testing.T) {
	inScope(t, context.Background(), func(outerCtx context.Context) {
		//nolint:contextcheck // a second, unrelated scope: rooted outside the first on purpose
		inScope(t, context.Background(), func(ctx context.Context) {
			other := streampool.NewWave(outerCtx)
			task := streampool.NewTaskLauncher(func(context.Context) error { return nil })
			assert.Panics(t, func() { _ = task.In(other).Start(ctx) })
			other.Close()
		})
	})
}

// TestRunScope_ClosedWave: a closed wave takes submits until it is done, and
// refuses them after that.
func TestRunScope_ClosedWave(t *testing.T) {
	var ran atomic.Int32
	inScope(t, context.Background(), func(ctx context.Context) {
		w := streampool.NewWave(ctx)
		release := make(chan struct{})
		child := streampool.NewTaskLauncher(func(context.Context) error { ran.Add(1); return nil })
		parent := streampool.NewTaskLauncher(func(ctx context.Context) error {
			<-release
			return child.Start(ctx)
		})
		require.NoError(t, parent.In(w).Start(ctx))
		w.Close()
		require.NoError(t, child.In(w).Start(ctx))
		require.NoError(t, child.In(streampool.NewWave(ctx)).Start(ctx))
		close(release)
		require.NoError(t, w.Drain(ctx))
		require.ErrorIs(t, child.In(w).Start(ctx), streampool.ErrWaveDone)
		require.NoError(t, streampool.Drain(ctx))
		require.ErrorIs(t, child.Start(ctx), streampool.ErrWaveDone)
	})
	assert.Equal(t, int32(3), ran.Load())
}

// TestRunScope_DrainClosesEveryWave: the scope's Drain closes every wave,
// and NewWave panics after it starts.
func TestRunScope_DrainClosesEveryWave(t *testing.T) {
	inScope(t, context.Background(), func(ctx context.Context) {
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
