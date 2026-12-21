// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// inPool runs fn on the test goroutine inside a pool scope and requires that
// WithPool, which drains the pool after fn returns, reports no error.
func inPool(tb testing.TB, ctx context.Context, fn func(ctx context.Context)) {
	tb.Helper()
	require.NoError(tb, WithPool(ctx, func(ctx context.Context) error {
		fn(ctx)
		return nil
	}))
}
