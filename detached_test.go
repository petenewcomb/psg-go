// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool_test

import (
	"context"
	"testing"

	"github.com/petenewcomb/streampool"
	"github.com/stretchr/testify/require"
)

// A server detaches its requests from the cancellation of its own context, and
// gives each one a cancellation of its own. The scope of a request goes on when
// the server's context ends.
func TestRun_UnderADetachedContext(t *testing.T) {
	chk := require.New(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sum := 0
	err := streampool.Run(ctx, func(ctx context.Context) error {
		serve := streampool.NewTaskLauncher(func(ctx context.Context) error {
			_ = ctx.Done() // the server waits for its end
			request, end := context.WithCancel(context.WithoutCancel(ctx))
			defer end()
			cancel()
			<-ctx.Done()
			return streampool.Run(request, func(ctx context.Context) error {
				add := streampool.NewFnSkimmer(func(_ context.Context, v int, _ error) error {
					sum += v
					return nil
				})
				work := streampool.NewFnLauncher(func(ctx context.Context, v int, _ error) error {
					return add.Submit(ctx, v)
				})
				for i := range 10 {
					if err := work.Submit(ctx, i); err != nil {
						return err
					}
				}
				return nil
			})
		})
		return serve.Start(ctx)
	})
	if err != nil {
		chk.ErrorIs(err, context.Canceled) // of the outer scope
	}
	chk.Equal(45, sum)
}
