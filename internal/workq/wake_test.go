// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package workq

import "sync/atomic"

// countingSource records forwards, standing in for a pool whose wake died
// unused. item, when set, is the work its wakes carry — the item the
// source's fill enabled.
type countingSource struct {
	forwards  atomic.Int64
	delivered atomic.Bool
	item      Work
}

// wake mints a conserved wake from the source.
func (s *countingSource) wake() testWake { return testWake{src: s, item: s.item} }

// testWake is the test's concrete [Notification]: it names its source,
// counts the forward that settles it, and carries the item the source's
// fill enabled, if any. The zero value is valueless.
type testWake struct {
	src  *countingSource
	item Work
}

func (n testWake) Forward() {
	if n.src != nil {
		n.src.forwards.Add(1)
	}
}

func (n testWake) Conserved() bool { return n.src != nil }

// Announces implements [Carrier]: the wake carries w.
func (n testWake) Announces(w Work) bool { return n.item != nil && n.item == w }
