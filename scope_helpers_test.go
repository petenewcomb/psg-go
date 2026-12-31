// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool_test

import (
	"context"
	"testing"

	"github.com/petenewcomb/streampool"
	"github.com/stretchr/testify/require"
)

// inScope runs fn on the test goroutine inside a scope and requires that
// Run, which drains the scope after fn returns, reports no error.
func inScope(tb testing.TB, ctx context.Context, fn func(ctx context.Context)) {
	tb.Helper()
	require.NoError(tb, streampool.Run(ctx, func(ctx context.Context) error {
		fn(ctx)
		return nil
	}))
}
