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
// runs once the permit is released: the handler waits for the permit, and
// nobody skims the wave after the handler ran.
func TestNestedPost_HandlerWaitsForPermit(t *testing.T) {
	chk := require.New(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	inScope(t, ctx, func(ctx context.Context) {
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
			return nested.Start(ctx) // the permit is held
		}).In(w)

		chk.NoError(holder.Start(ctx))
		<-holding
		chk.NoError(skimmer.Submit(ctx, 1))
		time.AfterFunc(5*time.Millisecond, func() { close(release) })
		chk.NoError(TrySkimAll(ctx)) // runs the handler; the wave is not driven again until the end

		select {
		case <-ran:
		case <-ctx.Done():
			t.Fatal("the nested task did not run after its permit was released")
		}
		chk.NoError(w.Drain(ctx))
	})
}
