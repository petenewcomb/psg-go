// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool_test

import (
	"context"
	"testing"
	"time"

	. "github.com/petenewcomb/streampool"
	"github.com/stretchr/testify/require"
)

// A task started from inside a skim handler whose permit is held elsewhere
// is retried by the scheduler, not by the wave's drive: nobody skims the
// wave after the handler ran, and the task must still run once the permit
// is released.
func TestNestedPost_MissRetriedByScheduler(t *testing.T) {
	chk := require.New(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	inPool(t, ctx, func(ctx context.Context) {
		w := NewWave(ctx)
		lim := NewSemaphore(1)
		release := make(chan struct{})
		holding := make(chan struct{})
		holder := NewTaskLauncher(func(context.Context) error {
			close(holding)
			<-release
			return nil
		}).WithLimits(lim).In(w)
		ran := make(chan struct{})
		nested := NewTaskLauncher(func(context.Context) error {
			close(ran)
			return nil
		}).WithLimits(lim).In(w)
		skimmer := NewFnSkimmer(func(ctx context.Context, _ int, _ error) error {
			return nested.Start(ctx) // the permit is held: the inline try misses
		}).In(w)

		chk.NoError(holder.Start(ctx))
		<-holding
		chk.NoError(skimmer.Submit(ctx, 1))
		chk.NoError(TrySkimAll(ctx)) // runs the handler; the wave is not driven again until the end

		close(release)
		select {
		case <-ran:
		case <-ctx.Done():
			t.Fatal("the nested task was not retried after its permit was released")
		}
		chk.NoError(w.Drain(ctx))
	})
}
