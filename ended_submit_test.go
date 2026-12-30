// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool_test

import (
	"context"
	"testing"
	"time"

	"github.com/petenewcomb/streampool"
	"github.com/stretchr/testify/require"
)

type derivedKey struct{}

// A submit with a context whose extent ended is refused, also with a wave of
// its own, and its pool ends as usual.
func TestSubmit_AfterTheExtent(t *testing.T) {
	task := streampool.NewTaskLauncher(func(context.Context) error { return nil })
	sk := streampool.NewFnSkimmer(func(context.Context, int, error) error { return nil })
	var kept context.Context
	require.NoError(t, streampool.WithPool(context.Background(), func(ctx context.Context) error {
		wave := streampool.NewWave(ctx)
		fn := streampool.NewMultiFunnel(streampool.NewAccumulatorFactory(func() streampool.Accumulator[int] {
			return streampool.FuncAccumulator[int]{
				AccumulateFn: func(context.Context, int, error) (streampool.FlushPlan, error) {
					return streampool.FlushAtClose(), nil
				},
			}
		})).In(wave)
		ended := make(chan context.Context, 1)
		require.NoError(t, streampool.NewTaskLauncher(func(ctx context.Context) error {
			ended <- ctx
			return nil
		}).Start(ctx))
		kept = <-ended
		require.Eventually(t, func() bool { return kept.Err() != nil }, 10*time.Second, time.Millisecond)
		for name, submit := range map[string]func() error{
			"launcher":        func() error { return task.Start(kept) },
			"launcher, wave":  func() error { return task.In(wave).Start(kept) },
			"launcher, try":   func() error { _, err := task.TryStart(kept, time.Time{}); return err },
			"skimmer":         func() error { return sk.Submit(kept, 1) },
			"skimmer, try":    func() error { _, err := sk.TrySubmit(kept, time.Time{}, 1); return err },
			"funnel":          func() error { return fn.Submit(kept, 1) },
			"funnel, try":     func() error { _, err := fn.TrySubmit(kept, time.Time{}, 1); return err },
			"a derived value": func() error { return task.Start(context.WithValue(kept, derivedKey{}, 1)) },
		} {
			require.ErrorIs(t, submit(), streampool.ErrExtentEnded, name)
		}
		return nil
	}))
}
