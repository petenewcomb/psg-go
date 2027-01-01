// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streamhttp

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOnlyCancelled(t *testing.T) {
	left, late := context.Canceled, errors.New("late")
	require.True(t, onlyCancelled(left, left))
	require.True(t, onlyCancelled(errors.Join(left, fmt.Errorf("a task: %w", left)), left))
	require.False(t, onlyCancelled(errors.Join(left, late), left))
	require.False(t, onlyCancelled(fmt.Errorf("a task: %w", errors.Join(left, late)), left))
	require.False(t, onlyCancelled(left, nil))
}
