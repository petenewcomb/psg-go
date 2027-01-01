// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package gomaxprocs_test

import (
	"runtime"
	"testing"
	"time"

	"github.com/petenewcomb/streampool/internal/gomaxprocs"
	"github.com/stretchr/testify/require"
)

// TestCurrentFollowsGOMAXPROCS: Current returns GOMAXPROCS, sees a change within about a
// refresh period while it is in use, and stops refreshing once it is not.
func TestCurrentFollowsGOMAXPROCS(t *testing.T) {
	chk := require.New(t)
	before := runtime.GOMAXPROCS(0)
	t.Cleanup(func() { runtime.GOMAXPROCS(before) })

	chk.Equal(before, gomaxprocs.Current())
	chk.True(gomaxprocs.Armed())

	changed := before + 1
	runtime.GOMAXPROCS(changed)
	chk.Eventually(func() bool { return gomaxprocs.Current() == changed },
		3*gomaxprocs.RefreshPeriod, 10*time.Millisecond, "a change is seen while Current is in use")

	chk.Eventually(func() bool { return !gomaxprocs.Armed() },
		4*gomaxprocs.RefreshPeriod, 50*time.Millisecond, "the timer stops when Current is not called")
	chk.Equal(changed, gomaxprocs.Current())
	chk.True(gomaxprocs.Armed(), "the next call re-arms it")
}

// TestMaxParallelismIsBoundedByCPUs: MaxParallelism follows GOMAXPROCS up to the
// number of CPUs the process can use, and no further.
func TestMaxParallelismIsBoundedByCPUs(t *testing.T) {
	chk := require.New(t)
	before := runtime.GOMAXPROCS(0)
	t.Cleanup(func() {
		runtime.GOMAXPROCS(before)
		gomaxprocs.Refresh()
	})
	cpus := runtime.NumCPU()

	runtime.GOMAXPROCS(1)
	gomaxprocs.Refresh()
	chk.Equal(1, gomaxprocs.MaxParallelism())

	runtime.GOMAXPROCS(cpus + 3)
	gomaxprocs.Refresh()
	chk.Equal(cpus+3, gomaxprocs.Current())
	chk.Equal(cpus, gomaxprocs.MaxParallelism(), "more processors than CPUs")
}
