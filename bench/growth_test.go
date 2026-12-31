// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package bench

import (
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestGoroutinesDoNotGrowWithRunLength drives a dispatcher for one length of
// time and for four times that. Goroutines that wait for a stage which cannot
// keep up must hold back intake, so the peak number of goroutines must not
// depend on how long the producers submit.
func TestGoroutinesDoNotGrowWithRunLength(t *testing.T) {
	if testing.Short() {
		t.Skip("takes seconds for each cell")
	}
	const (
		length = time.Second
		factor = 4
		// Growth without a bound is by about factor.
		maxRatio = 2.0
		// The peak of a bounded run depends on whether a burst falls into it: 22 to
		// 304 in runs of 1 to 64 s on 4 processors, where a build without the bound
		// has 30,000 and more after 4 s. Below this, the ratio says nothing.
		unremarkable = 1000.0
		// Idle workers of one run would hide the growth of the next.
		idleGoroutines = 50
		idleWait       = time.Minute
	)
	suts := []struct {
		label string
		make  func() dispatcher
	}{
		{"handler", func() dispatcher { return &handlerDispatcher{} }},
		{"unlimited-skim", func() dispatcher { return &streampoolDispatcher{unlimited: true, skim: true} }},
	}
	wl, bd := workloads[2], bodies[0]
	require.Equal(t, "short", wl.name)
	require.Equal(t, "sleep", bd.name)
	for _, sut := range suts {
		for _, p := range pdSweep(bd) {
			t.Run("regime="+p.regime+"/sut="+sut.label, func(t *testing.T) {
				peakOver := func(d time.Duration) float64 {
					require.Eventually(t, func() bool { return runtime.NumGoroutine() <= idleGoroutines },
						idleWait, 10*time.Millisecond, "idle workers of the run before do not leave")
					peak := newGoroutinePeak()
					drive(sut.make(), wl, bd, p, d, nil)
					peak.stop()
					return float64(peak.max())
				}
				short, long := peakOver(length), peakOver(factor*length)
				t.Logf("peak goroutines: %.0f in %v, %.0f in %v", short, length, long, factor*length)
				require.LessOrEqual(t, long, max(maxRatio*short, unremarkable), "peak goroutines grow with the length of the run")
			})
		}
	}
}
