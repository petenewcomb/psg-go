// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package workq

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/petenewcomb/streampool/internal/rdvq"
	"github.com/petenewcomb/streampool/internal/trace"
)

// Governed is a wave's work queue: the accepted-work engine plus the
// governor that holds a top-level submitter while the wave's backlog is
// high. The backlog is the work on the queue that has not yet run, counted
// by the engine at its doors ([Governed.Accept], the pull's fresh door, and
// the controller's postpone door for a nested miss) and released at each
// item's post-run free;
// while it is at or above the threshold the gate is closed and [Governed.Admit]
// parks the submitter, who pumps the queue down before adding more.
//
// Parked submitters are released one at a time (a counted threshold, so
// "satisfied" is decidable at the site; docs/notification-conservation.md,
// amendment 2026-09-06): the decrement that crosses back below the threshold
// wakes one, and every exit from Admit after a park wakes the next, until a
// woken party finds the gate closed again and parks.
type Governed[N Notification] struct {
	accepted Accepted[N]
	backlog  backlog[N]
}

// backlog is the governor's count and gate. depth is kept by the engine;
// threshold is the tunable the gate closes at; upstream holds the parked
// submitters.
type backlog[N Notification] struct {
	depth     atomic.Int32
	threshold int32
	upstream  rdvq.Waiters[N]
}

// Init initializes the queue. threshold is the backlog depth at which the
// gate closes (a tunable; see docs/plan/skim-buffer-fold.md). The queue
// spawns no workers: the wave drives its own work.
func (g *Governed[N]) Init(threshold int32) {
	g.backlog.threshold = threshold
	g.backlog.upstream.Init()
	g.accepted.Init(nil)
	g.accepted.backlog = &g.backlog
}

// Reset returns the queue to its rest state; see [Accepted.Reset]. A
// nonzero backlog at rest is a framework bug (every counted item is freed
// by the engine before the wave is Done) and panics.
func (g *Governed[N]) Reset() {
	g.accepted.Reset()
	if d := g.backlog.depth.Load(); d != 0 {
		panic("workq: Governed.Reset with nonzero backlog")
	}
	g.backlog.upstream.Reset()
}

// Listener returns the queue's wake relay; see [Accepted.Listener].
func (g *Governed[N]) Listener() *rdvq.Listener[N] { return g.accepted.Listener() }

// ExecuteOne drives one item; see [Accepted.ExecuteOne].
func (g *Governed[N]) ExecuteOne(ctx context.Context, addWorkFn AddWorkFunc[N], onSecure func()) error {
	return g.accepted.ExecuteOne(ctx, addWorkFn, onSecure)
}

// TryExecuteOne attempts one item without blocking; see [Accepted.TryExecuteOne].
func (g *Governed[N]) TryExecuteOne(ctx context.Context, addWorkFn TryAddWorkFunc[N]) (bool, error) {
	return g.accepted.TryExecuteOne(ctx, addWorkFn)
}

// Accept queues w as fresh work, counted toward the backlog, and wakes a
// parked worker; see [Accepted.Accept].
func (g *Governed[N]) Accept(w Work[N]) { g.accepted.Accept(w) }

// BlockFunc is a caller's park: it registers in waiters, confirms the wait is
// still needed with confirmFn, and blocks until notified, deadline, or ctx.
// The wave's is a block-and-help that pumps the wave's own queue while parked.
type BlockFunc[N Notification] func(ctx context.Context, deadline time.Time, waiters *rdvq.Waiters[N],
	confirmFn func() bool) error

// Admit holds a top-level submitter while the gate is closed. With a nil
// block it reports at once; otherwise it parks at block, the caller's park
// in the upstream waiter set, re-checking after each notification, and
// after a park every exit — admitted or error — wakes the next parked
// submitter (release by chain).
//
//nolint:contextcheck // background context used only for tracing
func (g *Governed[N]) Admit(ctx context.Context, block BlockFunc[N]) (admitted bool, err error) {
	traceRegion := "workq.Governed.Admit"
	b := &g.backlog
	if !b.gated() {
		return true, nil
	}
	if block == nil {
		Census.PostponeGovernor.Add(1)
		return false, nil
	}
	defer trace.StartRegion(ctx, traceRegion).End()
	parked := false
	for b.gated() {
		trace.Logf(ctx, traceRegion, "Governed(%p) gated at depth %d: parking", g, b.depth.Load())
		parked = true
		if err = block(ctx, time.Time{}, &b.upstream, b.gated); err != nil {
			break
		}
	}
	if parked {
		// The chain: whoever we were released by, release the next. A miss
		// (nobody parked) is harmless; a party between its check and its
		// registration re-checks in its confirm.
		Census.GovernorChain.Add(1)
		b.upstream.Notify(*new(N))
	}
	return err == nil, err
}

// gated reports whether the gate is closed; it is also the park's confirm
// ("still wait?").
func (b *backlog[N]) gated() bool { return b.depth.Load() >= b.threshold }

// enter counts an item onto the queue.
func (b *backlog[N]) enter() { b.depth.Add(1) }

// leave counts an item off the queue after it ran. The decrement that
// crosses back below the threshold starts the release chain.
//
//nolint:contextcheck // background context used only for tracing
func (b *backlog[N]) leave() {
	d := b.depth.Add(-1)
	switch {
	case d < 0:
		panic("workq: backlog decremented below zero")
	case d == b.threshold-1:
		trace.Logf(context.Background(), "workq.backlog.leave", "backlog=%p crossed below threshold %d", b, b.threshold)
		Census.GovernorReleases.Add(1)
		b.upstream.Notify(*new(N))
	}
}
