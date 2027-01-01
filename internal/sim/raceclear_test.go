// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package sim

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// If a new Go version changes the race detector's memory layout, this fails.
func TestRaceClears(t *testing.T) {
	if !raceClearsKnown {
		t.Skip("needs the race detector on linux/amd64")
	}
	before := raceClears()
	require.Equal(t, before, raceClears())
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() { // uses up the detector's clocks
			var n atomic.Int64
			for end := time.Now().Add(30 * time.Second); time.Now().Before(end) && raceClears() == before; {
				for range 1000 {
					n.Add(1)
				}
			}
		})
	}
	wg.Wait()
	n := raceClears()
	require.Greater(t, n, before)
	require.Equal(t, n, raceClears())
}
