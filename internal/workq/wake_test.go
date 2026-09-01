// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package workq

import "sync/atomic"

// countingSource records forwards, standing in for a pool whose wake died
// unused.
type countingSource struct {
	forwards  atomic.Int64
	delivered atomic.Bool
}

// testWake is the test's concrete [Notification]: it names its source and
// counts the forward that settles it. The zero value is valueless.
type testWake struct {
	src *countingSource
}

func (n testWake) Forward() {
	if n.src != nil {
		n.src.forwards.Add(1)
	}
}

func (n testWake) Conserved() bool { return n.src != nil }
