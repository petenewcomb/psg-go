// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	streampool "github.com/petenewcomb/streampool"
)

// TestWithPool_EndWakesGoroutinesLeftBehind: a goroutine that fn or a body left on
// the ctx's Done channel wakes when its pool returns, a nested pool included.
func TestWithPool_EndWakesGoroutinesLeftBehind(t *testing.T) {
	woke := make(chan struct{}, 3)
	leave := func(ctx context.Context) {
		done := ctx.Done()
		go func() { <-done; woke <- struct{}{} }()
	}
	await := func(n int) {
		t.Helper()
		for range n {
			select {
			case <-woke:
			case <-time.After(10 * time.Second):
				require.Fail(t, "a goroutine left behind did not wake")
			}
		}
	}
	require.NoError(t, streampool.WithPool(context.Background(), func(ctx context.Context) error {
		leave(ctx)
		return streampool.NewTaskLauncher(func(ctx context.Context) error {
			leave(ctx)
			if err := streampool.WithPool(ctx, func(ctx context.Context) error {
				leave(ctx)
				return nil
			}); err != nil {
				return err
			}
			await(1)
			return ctx.Err()
		}).Start(ctx)
	}))
	await(2)
}

// foreignCtx has a Done channel that is not the context package's.
type foreignCtx struct {
	context.Context //nolint:containedctx // a context of a foreign type
	done            chan struct{}
}

var errForeign = errors.New("the server stops")

func (f *foreignCtx) Done() <-chan struct{} { return f.done }
func (f *foreignCtx) Err() error {
	select {
	case <-f.done:
		return errForeign
	default:
		return nil
	}
}

// TestWithPool_ForeignCancel: a pool under a ctx with a Done channel of its own ends
// with it while bodies and submits wait.
func TestWithPool_ForeignCancel(t *testing.T) {
	for range 100 {
		base := &foreignCtx{context.Background(), make(chan struct{})}
		one := streampool.NewSemaphore(1)
		err := streampool.WithPool(base, func(ctx context.Context) error {
			inner := streampool.NewTaskLauncher(func(ctx context.Context) error {
				<-ctx.Done()
				return nil
			}).WithLimits(one)
			time.AfterFunc(200*time.Microsecond, func() { close(base.done) })
			for range 4 {
				_ = streampool.NewTaskLauncher(inner.Start).Start(ctx) // may be cancelled
			}
			return inner.Start(ctx)
		})
		require.ErrorIs(t, err, errForeign)
	}
}

// TestWithPool_Allocs: a pool allocates nothing until user code uses its ctx's
// cancellation.
func TestWithPool_Allocs(t *testing.T) {
	if raceEnabled {
		t.Skip("sync.Pool drops items at random under the race detector")
	}
	user, cancel := context.WithCancel(context.Background())
	defer cancel()
	for _, base := range []context.Context{context.Background(), user} {
		require.Zero(t, allocsPerOp(t, 100, 1000, func() {
			_ = streampool.WithPool(base, func(context.Context) error { return nil })
		}))
	}
}
