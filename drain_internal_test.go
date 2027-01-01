// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDrain_EndsWithItsWave: a drain returns when its own wave is done, also while
// handlers of another wave are ready.
func TestDrain_EndsWithItsWave(t *testing.T) {
	inScope(t, context.Background(), func(ctx context.Context) {
		own, other := NewWave(ctx), NewWave(ctx)
		ownImpl := waveImplOf(own)
		release := make(chan struct{})
		require.NoError(t, NewTaskLauncher(func(context.Context) error {
			<-release
			return nil
		}).In(own).Start(ctx))

		var handled atomic.Int32
		sink := NewFnSkimmer(func(context.Context, int, error) error {
			if handled.Add(1) == 1 { // the drain's first handler: its wave ends meanwhile
				close(release)
				assert.Eventually(t, ownImpl.state.IsDone, 5*time.Second, 100*time.Microsecond)
			}
			return nil
		}).In(other)
		own.Close()
		// Submitted from a body: a submit at the top level runs the handlers itself.
		require.NoError(t, NewTaskLauncher(func(ctx context.Context) error {
			return errors.Join(sink.Submit(ctx, 1), sink.Submit(ctx, 2))
		}).In(other).Start(ctx))
		rs := ownImpl.scope
		require.Eventually(t, func() bool { return rs.unskimmed.count.Load() == 2 }, 5*time.Second, 100*time.Microsecond)

		require.NoError(t, own.Drain(ctx))
		assert.Equal(t, int32(1), handled.Load(), "the drain ran a handler after its wave was done")
		require.NoError(t, other.Drain(ctx))
		assert.Equal(t, int32(2), handled.Load())
	})
}

// TestDrain_EveryDrainEnds: a wave's Done ends every drain that waits for it.
func TestDrain_EveryDrainEnds(t *testing.T) {
	inScope(t, context.Background(), func(ctx context.Context) {
		w := NewWave(ctx)
		release := make(chan struct{})
		require.NoError(t, NewTaskLauncher(func(context.Context) error {
			<-release
			return nil
		}).In(w).Start(ctx))
		const drains = 8
		var wg sync.WaitGroup
		for range drains {
			wg.Add(1)
			go func() {
				defer wg.Done()
				assert.NoError(t, w.Drain(ctx))
			}()
		}
		time.Sleep(settle) // most of them wait by now; a late one returns at once
		close(release)
		wg.Wait()
	})
}
