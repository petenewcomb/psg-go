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

// sweepDeadline bounds how long a cancelled pool may take to end once
// nothing of its own is running.
const sweepDeadline = 2 * time.Second

// holdLimiter starts a pool that takes l's only permit and keeps it until
// the returned release is called; release waits for that pool to end.
func holdLimiter(t *testing.T, l streampool.Limiter) (release func()) {
	t.Helper()
	held := make(chan struct{})
	free := make(chan struct{})
	ended := make(chan error, 1)
	holder := streampool.NewTaskLauncher(func(context.Context) error {
		close(held)
		<-free
		return nil
	}).WithLimits(l)
	go func() {
		ended <- streampool.WithPool(context.Background(), holder.Start)
	}()
	<-held
	return func() {
		close(free)
		require.NoError(t, <-ended)
	}
}

// awaitPoolEnd waits for a cancelled pool's WithPool to return and checks
// that it returned the cause.
func awaitPoolEnd(t *testing.T, base context.Context, ended <-chan error, cause error, what string) {
	t.Helper()
	select {
	case err := <-ended:
		assert.ErrorIs(t, err, cause)
	case <-time.After(sweepDeadline):
		require.ErrorIs(t, context.Cause(base), cause, "the pool was never cancelled: the dispatch did not rest")
		t.Fatalf("the cancelled pool did not end while %s", what)
	}
}

// TestWithPool_CancelSweepsLimiterRest: a body's nested dispatch that
// rests at a limiter another pool keeps busy is freed by its pool's cancel;
// WithPool does not wait for the limiter to deliver.
func TestWithPool_CancelSweepsLimiterRest(t *testing.T) {
	l := streampool.NewSemaphore(1)
	release := holdLimiter(t, l)
	defer release()

	cause := errors.New("stop")
	base, cancel := context.WithCancelCause(context.Background())
	var ran atomic.Bool
	child := streampool.NewTaskLauncher(func(context.Context) error { ran.Store(true); return nil }).WithLimits(l)
	parent := streampool.NewTaskLauncher(func(ctx context.Context) error {
		if err := child.Start(ctx); err != nil {
			return err
		}
		cancel(cause)
		return nil
	})
	ended := make(chan error, 1)
	go func() {
		ended <- streampool.WithPool(base, parent.Start)
	}()
	awaitPoolEnd(t, base, ended, cause, "its nested dispatch rested at a busy limiter")
	assert.False(t, ran.Load(), "the rested dispatch is freed unrun")
}

// TestWithPool_CancelSweepsRegulatorRest: a skim handler's submit that
// rests at a Regulator gate kept saturated by another pool is freed by its
// pool's cancel; WithPool does not wait for the gate to clear.
func TestWithPool_CancelSweepsRegulatorRest(t *testing.T) {
	l := streampool.NewSemaphore(1)
	release := holdLimiter(t, l)

	// Saturate reg from another pool: a body dispatches two ops of reg that
	// wait at the held limiter (one rests, the second parks the body), so
	// reg counts two waiting ops until the limiter is released.
	reg := streampool.NewRegulator()
	waiting := streampool.NewTaskLauncher(func(context.Context) error { return nil },
		streampool.RegulatedBy(reg)).WithLimits(l)
	saturator := streampool.NewTaskLauncher(func(ctx context.Context) error {
		if err := waiting.Start(ctx); err != nil {
			return err
		}
		return waiting.Start(ctx) // parks this body
	})
	saturatorEnded := make(chan error, 1)
	go func() {
		saturatorEnded <- streampool.WithPool(context.Background(), saturator.Start)
	}()
	require.Eventually(t, func() bool { return streampool.PermitWaiting(reg) == 2 }, 10*time.Second, time.Millisecond)
	defer func() {
		release()
		require.NoError(t, <-saturatorEnded)
	}()

	cause := errors.New("stop")
	base, cancel := context.WithCancelCause(context.Background())
	var ran atomic.Bool
	gated := streampool.NewTaskLauncher(func(context.Context) error { ran.Store(true); return nil },
		streampool.RegulatedBy(reg))
	sk := streampool.NewFnSkimmer(func(ctx context.Context, _ int, _ error) error {
		if err := gated.Start(ctx); err != nil {
			return err
		}
		cancel(cause)
		return nil
	})
	ended := make(chan error, 1)
	go func() {
		ended <- streampool.WithPool(base, func(ctx context.Context) error {
			return sk.Submit(ctx, 1)
		})
	}()
	awaitPoolEnd(t, base, ended, cause, "a handler's submit rested at a saturated Regulator")
	assert.False(t, ran.Load(), "the rested submit is freed unrun")
}

// A submit that a cancellation ends returns the cancellation's cause, as
// WithPool does.
func TestSubmit_ReturnsTheCause(t *testing.T) {
	cause := errors.New("cause")
	for name, submit := range map[string]func(ctx context.Context, w streampool.Launcher[struct{}], cancel func()) error{
		"top-level, waits": func(ctx context.Context, w streampool.Launcher[struct{}], cancel func()) error {
			time.AfterFunc(time.Millisecond, cancel)
			return w.Start(ctx)
		},
		"top-level, already canceled": func(ctx context.Context, w streampool.Launcher[struct{}], cancel func()) error {
			cancel()
			return w.Start(ctx)
		},
		"try, already canceled": func(ctx context.Context, w streampool.Launcher[struct{}], cancel func()) error {
			cancel()
			_, err := w.TryStart(ctx, time.Now().Add(time.Hour))
			return err
		},
		"body, waits": func(ctx context.Context, w streampool.Launcher[struct{}], cancel func()) error {
			got := make(chan error, 1)
			err := streampool.NewTaskLauncher(func(ctx context.Context) error {
				_ = w.Start(ctx) // rests at the limiter, so the next one waits
				time.AfterFunc(time.Millisecond, cancel)
				got <- w.Start(ctx)
				return nil
			}).Start(ctx)
			return errors.Join(err, <-got)
		},
	} {
		t.Run(name, func(t *testing.T) {
			l := streampool.NewSemaphore(1)
			release := holdLimiter(t, l)
			defer release()
			base, cancel := context.WithCancelCause(context.Background())
			err := streampool.WithPool(base, func(ctx context.Context) error {
				w := streampool.NewTaskLauncher(func(context.Context) error { return nil }).WithLimits(l)
				err := submit(ctx, w, func() { cancel(cause) })
				require.ErrorIs(t, err, cause)
				require.NotErrorIs(t, err, context.Canceled)
				return nil
			})
			require.ErrorIs(t, err, cause)
		})
	}
}
