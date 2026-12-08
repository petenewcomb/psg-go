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
