// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"github.com/petenewcomb/streampool/internal/omnipool"
	"github.com/petenewcomb/streampool/internal/workq"
)

// poolScope is a pool scope's internal object: it owns the pool's work
// queue, which every wave of the pool shares (WORKING_NOTES (B) DELTA 1,
// PN 2026-10-18). It is pooled and reference-counted: each wave of the pool
// holds a reference from its creation to its recycle, so the queue outlives
// every item that can reach it (items count against their wave, and an item
// resting at a permit pool attends through the queue's relay). Init brings
// the queue up once per allocation (the queue is never re-Inited); Reset
// asserts it drained.
type poolScope struct {
	omnipool.StrongRefCounter

	// workQueue is the pool's pump: skim work submitted to any wave of the
	// pool lands here and is driven by whoever skims, drains, or helps.
	workQueue workq.Accepted[hint]
}

var poolScopePool = omnipool.ForRefCounted[poolScope]()

// Init brings up the warm queue once per physical allocation
// ([omnipool.Initer]).
func (ps *poolScope) Init() { ps.workQueue.Init(nil) }

// Reset recycles the scope at its last reference ([omnipool.Resetter]); the
// queue's Reset asserts that it drained. It must not touch the embedded
// counter.
func (ps *poolScope) Reset() { ps.workQueue.Reset() }
