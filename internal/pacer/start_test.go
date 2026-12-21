// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package pacer_test

import (
	"runtime"
	"testing"

	"github.com/petenewcomb/streampool/internal/pacer"
	"github.com/stretchr/testify/require"
)

// TestStartsUntrackedOnOneProcessor: with one processor no start is tracked, and a missing
// start is safe to pend and signal; with more, a start is a signal to give.
func TestStartsUntrackedOnOneProcessor(t *testing.T) {
	chk := require.New(t)
	s := pacer.NewStart()
	if runtime.GOMAXPROCS(0) == 1 {
		chk.Nil(s)
	} else {
		chk.NotNil(s)
	}
	s.Pending()
	s.Signal()
	pacer.Wait()
}
