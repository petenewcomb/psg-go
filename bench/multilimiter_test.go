// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package bench

import (
	"context"
	"fmt"
	"testing"

	"github.com/petenewcomb/streampool"
)

// ── Multi-limiter matrix ──────────────────────────────────────────────────────
//
// BenchmarkMultiLimiter measures what the joint (multi-limiter) machinery costs
// relative to the single-limiter path, through two differential pairs run on the
// same harness as BenchmarkDispatch:
//
//   - limits1 vs limits2: identical dispatch and body; the launcher binds one
//     semaphore vs two, EVERY semaphore at the full capacity D, so the effective
//     concurrency bound is identical and the delta is pure joint-gate overhead
//     (canonical-order acquisition, two demand queues, two releases).
//   - limits1-subwave vs limits2-subwave: the body additionally opens a pool
//     and drives a one-task sub-wave of it to completion (Drain), which lends
//     the body's whole permit set across the drive and reacquires it
//     afterwards — the suspend/reclaim brackets. The delta between the pairs isolates the joint reclaim
//     (per-hold suspend scoping, the lend/withdraw rule, the lowest-rank-first
//     fixpoint) against the single-hold reclaim; the delta between subwave and
//     non-subwave variants prices the bracket machinery itself.
//
// The interesting numbers are, as ever, the p99/p99.9 dispatch and e2e tails
// under the heavytail workload and the overload regimes: that is where misses,
// postpones, and reclaim churn actually happen (an uncontended joint gate is
// just two fast-path acquires). The withdraw rule's fairness cost — a reclaim
// re-registering at the back of a pool's queue — would surface here as an e2e
// tail gap between limits2-subwave and limits1-subwave that grows with the
// P:D overload ratio (see weighted-acquisition.md "The joint reclaim").
type multiLimiterDispatcher struct {
	pool     heldPool
	wave     streampool.Wave
	launcher streampool.Launcher[func()]
	inner    streampool.Launcher[func()] // unbound; In(sub) per body for subwave variants
	limiters int
	subwave  bool
}

func (d *multiLimiterDispatcher) name() string {
	sw := ""
	if d.subwave {
		sw = "-subwave"
	}
	return fmt.Sprintf("limits%d%s", d.limiters, sw)
}

func (d *multiLimiterDispatcher) start(capacity int) {
	d.pool.open(func(ctx context.Context) {
		d.wave = streampool.NewWave(ctx)
	})
	body := func(ctx context.Context, task func(), _ error) error {
		if !d.subwave {
			task()
			return nil
		}
		// Drive the task through a one-shot sub-wave of a pool of its own: the
		// dispatch into it and the Drain both run under the enclosing body's
		// held permit set, engaging the suspend/reclaim brackets around each
		// park.
		return streampool.Run(ctx, func(ctx context.Context) error {
			sub := streampool.NewWave(ctx)
			if err := d.inner.In(sub).Submit(ctx, task); err != nil {
				return err
			}
			return sub.Drain(ctx)
		})
	}
	launcher := streampool.NewFnLauncher(body)
	limits := make([]streampool.Limiter, d.limiters)
	for i := range limits {
		limits[i] = streampool.NewSemaphore(capacity)
	}
	d.launcher = launcher.WithLimits(limits...).In(d.wave)
	d.inner = streampool.NewFnLauncher(
		func(_ context.Context, task func(), _ error) error {
			task()
			return nil
		})
}

func (d *multiLimiterDispatcher) submit(_ context.Context, task func()) {
	_ = d.launcher.Submit(d.pool.ctx, task) //nolint:contextcheck // the held pool's ctx, not the harness's
}

func (d *multiLimiterDispatcher) drain() {
	_ = d.pool.close()
}

func (d *multiLimiterDispatcher) stop() {}

// multiLimiterSUTs is the differential lineup (see the type comment).
var multiLimiterSUTs = []struct {
	label    string
	limiters int
	subwave  bool
}{
	{"limits0", 0, false},
	{"limits1", 1, false},
	{"limits2", 2, false},
	{"limits1-subwave", 1, true},
	{"limits2-subwave", 2, true},
}

// BenchmarkMultiLimiter is the joint-machinery cost matrix: variant × workload ×
// body × P:D regime, all streampool, differential by construction.
func BenchmarkMultiLimiter(b *testing.B) {
	for _, wl := range benchWorkloads() {
		for _, bd := range benchBodies() {
			for _, p := range benchSweep(bd) {
				for _, sut := range multiLimiterSUTs {
					name := fmt.Sprintf("workload=%s/body=%s/regime=%s/P=%d/D=%d/sut=%s",
						wl.name, bd.name, p.regime, p.producers, p.capacity, sut.label)
					b.Run(name, func(b *testing.B) {
						runComparison(b, func() dispatcher {
							return &multiLimiterDispatcher{limiters: sut.limiters, subwave: sut.subwave}
						}, wl, bd, p, sut.limiters > 0 && p.saturated())
					})
				}
			}
		}
	}
}
