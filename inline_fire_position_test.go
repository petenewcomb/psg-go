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

// TestInlineFireInBodyParksBodyPermit: a body holding the only permit of L
// opens a flow whose follow-up, at the end of the WithFlow call, starts a task on L.
// The inline fire continues the call's meta, so its dispatch is nested and its park releases
// the body's unit: the child runs. As a top-level permit root it would block
// on L while the body kept its unit.
func TestInlineFireInBodyParksBodyPermit(t *testing.T) {
	chk := require.New(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var ran atomic.Int32
	inScope(t, ctx, func(ctx context.Context) {
		wave := streampool.NewWave(ctx)
		l := streampool.NewSemaphore(1)
		child := streampool.NewTaskLauncher(func(context.Context) error {
			ran.Add(1)
			return nil
		}).WithLimits(l)
		parent := streampool.NewTaskLauncher(func(ctx context.Context) error {
			return streampool.WithFlow(ctx, func(context.Context) error { return nil },
				streampool.FlowFollowUpFn(func(ctx context.Context) error {
					return child.In(wave).Start(ctx)
				}))
		}).WithLimits(l)
		chk.NoError(parent.In(wave).Start(ctx))
		chk.NoError(wave.Drain(ctx))
	})
	chk.Equal(int32(1), ran.Load())
}
