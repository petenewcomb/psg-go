// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestJoinCancel_AfterTheCancellation: a party whose first wait starts just
// after the cancellation gets a closed channel, also when its parent never
// waited.
func TestJoinCancel_AfterTheCancellation(t *testing.T) {
	user, cancel := context.WithCancel(context.Background())
	parentCtx, parent := newBorrowedMeta(user, nil, nil, taskContext)
	_, child := newBorrowedMeta(parentCtx, parent, nil, taskContext)
	defer unrefMeta(parent)
	defer unrefMeta(child)
	cancel()
	select {
	case <-child.joinCancel():
	default:
		assert.Fail(t, "the channel is open after the cancellation")
	}
}
