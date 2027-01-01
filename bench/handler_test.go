// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package bench

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/petenewcomb/streampool"
)

// handlerDispatcher is a pipeline of two limited stages with a skimmer between
// them: a first-stage body sleeps for a short time and submits to the skimmer,
// whose handler submits the task to the second stage. Both limiters have the
// full capacity. Its dispatch latency includes every wait between the stages.
//
// With toSkimmer the task runs in the first stage, with no other work there, and
// the handler submits its result four times to a second skimmer in place of the
// second stage.
type handlerDispatcher struct {
	pool      heldPool
	first     streampool.Launcher[func()]
	toSkimmer bool
}

func (d *handlerDispatcher) name() string {
	if d.toSkimmer {
		return "handler-skim"
	}
	return "handler"
}

func (d *handlerDispatcher) start(capacity int) {
	const firstStageWork = 20 * time.Microsecond
	var wave streampool.Wave
	d.pool.open(func(ctx context.Context) { wave = streampool.NewWave(ctx) })
	if d.toSkimmer {
		d.startToSkimmer(wave, capacity)
		return
	}
	second := streampool.NewFnLauncher(func(_ context.Context, task func(), _ error) error {
		task()
		return nil
	}).WithLimits(streampool.NewSemaphore(capacity))
	between := streampool.NewFnSkimmer(func(ctx context.Context, task func(), _ error) error {
		return second.Submit(ctx, task)
	})
	d.first = streampool.NewFnLauncher(func(ctx context.Context, task func(), _ error) error {
		time.Sleep(firstStageWork)
		return between.Submit(ctx, task)
	}).WithLimits(streampool.NewSemaphore(capacity)).In(wave)
}

func (d *handlerDispatcher) startToSkimmer(wave streampool.Wave, capacity int) {
	const results = 4
	last := streampool.NewFnSkimmer(func(context.Context, int, error) error { return nil })
	between := streampool.NewFnSkimmer(func(ctx context.Context, _ int, _ error) error {
		for i := range results {
			if err := last.Submit(ctx, i); err != nil {
				return err
			}
		}
		return nil
	})
	d.first = streampool.NewFnLauncher(func(ctx context.Context, task func(), _ error) error {
		task()
		return between.Submit(ctx, 0)
	}).WithLimits(streampool.NewSemaphore(capacity)).In(wave)
}

func (d *handlerDispatcher) submit(_ context.Context, task func()) {
	_ = d.first.Submit(d.pool.ctx, task) //nolint:contextcheck // the held pool's ctx, not the harness's
}

func (d *handlerDispatcher) drain() { _ = d.pool.close() }

func (d *handlerDispatcher) stop() {}

// BenchmarkHandler measures a pipeline whose skim handler submits to a limited
// op, or to a skimmer (handlerDispatcher).
func BenchmarkHandler(b *testing.B) {
	benchmarkPipelines(b,
		func() dispatcher { return &handlerDispatcher{} },
		func() dispatcher { return &handlerDispatcher{toSkimmer: true} },
	)
}

// benchmarkPipelines runs the sweep of workloads, bodies and regimes for each system.
func benchmarkPipelines(b *testing.B, suts ...func() dispatcher) {
	b.Helper()
	for _, wl := range benchWorkloads() {
		for _, bd := range benchBodies() {
			for _, p := range benchSweep(bd) {
				for _, sut := range suts {
					name := fmt.Sprintf("workload=%s/body=%s/regime=%s/P=%d/D=%d/sut=%s",
						wl.name, bd.name, p.regime, p.producers, p.capacity, sut().name())
					b.Run(name, func(b *testing.B) {
						runComparison(b, sut, wl, bd, p, p.saturated())
					})
				}
			}
		}
	}
}
