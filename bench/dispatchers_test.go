// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package bench

import (
	"context"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/petenewcomb/streampool"
)

// ── Bound calibration: inline ─────────────────────────────────────────────────
// Each task runs on the producer that submits it: no dispatch at all. Each
// producer runs bodies back to back, so its cells measure the body and the
// harness alone, and its cpu-us/task is the floor against which a dispatcher's
// own cost per task is read. In a balanced cell (P = D) it is exactly the bound
// of a saturated system: D slots, each running bodies with no gap between them.

type inlineDispatcher struct{}

func (d *inlineDispatcher) name() string                          { return "inline" }
func (d *inlineDispatcher) start(int)                             {}
func (d *inlineDispatcher) submit(_ context.Context, task func()) { task() }
func (d *inlineDispatcher) drain()                                {}
func (d *inlineDispatcher) stop()                                 {}

// ── Baseline: unbounded goroutines ────────────────────────────────────────────
// A goroutine per task, no cap. Lowest dispatch latency (nothing to wait for) but
// goroutine count and memory grow with offered load — the explosion bounded pools
// exist to prevent. The control for "what does no backpressure cost in memory?"

type unboundedDispatcher struct{ wg sync.WaitGroup }

func (d *unboundedDispatcher) name() string { return "unbounded" }
func (d *unboundedDispatcher) start(int)    {}
func (d *unboundedDispatcher) submit(_ context.Context, task func()) {
	d.wg.Add(1)
	go func() { defer d.wg.Done(); task() }()
}
func (d *unboundedDispatcher) drain() { d.wg.Wait() }
func (d *unboundedDispatcher) stop()  {}

// ── Baseline: channel semaphore ───────────────────────────────────────────────
// A goroutine per task, gated by a buffered-channel semaphore of size capacity.
// Bounds concurrency but still spawns a goroutine per task (parked on the slow
// body), so the goroutine count tracks in-flight tasks, not capacity.

type semaphoreDispatcher struct {
	sem chan struct{}
	wg  sync.WaitGroup
}

func (d *semaphoreDispatcher) name() string { return "chan-semaphore" }
func (d *semaphoreDispatcher) start(capacity int) {
	d.sem = make(chan struct{}, capacity)
}
func (d *semaphoreDispatcher) submit(_ context.Context, task func()) {
	d.sem <- struct{}{} // blocks at capacity (backpressure)
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		defer func() { <-d.sem }()
		task()
	}()
}
func (d *semaphoreDispatcher) drain() { d.wg.Wait() }
func (d *semaphoreDispatcher) stop()  {}

// ── Baseline: naive fixed worker pool ─────────────────────────────────────────
// capacity worker goroutines draining a task channel. This is the
// "dispatcher-pinned / no split" stand-in: a worker running a slow body is
// unavailable to start the next task, so under a heavy body tail the dispatch
// latency tail tracks the body tail. The apples-to-apples control streampool's
// split is meant to beat on responsiveness.

type naivePoolDispatcher struct {
	tasks chan func()
	wg    sync.WaitGroup
}

func (d *naivePoolDispatcher) name() string { return "naive-pool" }
func (d *naivePoolDispatcher) start(capacity int) {
	d.tasks = make(chan func(), capacity)
	for range capacity {
		d.wg.Add(1)
		go func() {
			defer d.wg.Done()
			for t := range d.tasks {
				t()
			}
		}()
	}
}
func (d *naivePoolDispatcher) submit(_ context.Context, task func()) {
	d.tasks <- task // blocks when the buffer is full and all workers are busy
}
func (d *naivePoolDispatcher) drain() {
	close(d.tasks)
	d.wg.Wait()
}
func (d *naivePoolDispatcher) stop() {}

// ── Baseline: buffered channel, demand-spawned workers ────────────────────────
// The no-limiter control with backpressure: a task channel buffered to
// GOMAXPROCS, drained by workers that are spawned when a send would block and
// exit after idling — the shape of streampool's executor, without streampool.
// Body concurrency is not limited by the capacity; the worker cap
// (elasticWorkerFactor × GOMAXPROCS) only stops a CPU-bound body from growing
// the pool without end, and once it is reached a full buffer blocks the
// producer. Pairs with streampool-unlimited as chan-semaphore pairs with
// streampool.

const (
	elasticWorkerFactor = 16
	elasticIdleExit     = time.Second
)

type elasticPoolDispatcher struct {
	tasks   chan func()
	workers atomic.Int64
	limit   int64
	wg      sync.WaitGroup
}

func (d *elasticPoolDispatcher) name() string { return "elastic-pool" }
func (d *elasticPoolDispatcher) start(int) {
	procs := runtime.GOMAXPROCS(-1)
	d.tasks = make(chan func(), procs)
	d.limit = int64(elasticWorkerFactor * procs)
}
func (d *elasticPoolDispatcher) submit(_ context.Context, task func()) {
	select {
	case d.tasks <- task:
		if d.workers.Load() == 0 {
			d.spawn()
		}
		return
	default:
	}
	d.spawn()
	d.tasks <- task // blocks when the buffer is full and the pool is at its cap
}

// spawn starts a worker unless the pool is at its cap.
func (d *elasticPoolDispatcher) spawn() {
	for {
		n := d.workers.Load()
		if n >= d.limit {
			return
		}
		if d.workers.CompareAndSwap(n, n+1) {
			break
		}
	}
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		defer d.workers.Add(-1)
		idle := time.NewTimer(elasticIdleExit)
		defer idle.Stop()
		for {
			select {
			case t, ok := <-d.tasks:
				if !ok {
					return
				}
				t()
				idle.Reset(elasticIdleExit)
			case <-idle.C:
				return
			}
		}
	}()
}
func (d *elasticPoolDispatcher) drain() {
	close(d.tasks)
	d.wg.Wait()
}
func (d *elasticPoolDispatcher) stop() {}

// ── Subject: streampool ───────────────────────────────────────────────────────
// A Wave with a Launcher capped at capacity via a semaphore limiter. Bodies run on
// the shared executor pool (the dispatch/execution split); the scheduler that
// admits work is never pinned by a blocking body. Submit applies backpressure
// (skims + blocks on the limiter) exactly like the other bounded systems.

// heldPool holds a pool open from a dispatcher's start to its drain:
// WithPool runs on a goroutine of its own, hands its ctx to the dispatcher,
// and waits. The harness's producers submit with that ctx and are done
// with it before drain, which lets WithPool return and drain the pool.
type heldPool struct {
	ctx     context.Context //nolint:containedctx // the pool's top-level ctx, used by every submit
	release chan struct{}
	result  chan error
}

// open starts the pool and runs setup with its ctx before returning.
func (p *heldPool) open(setup func(ctx context.Context)) {
	ready := make(chan struct{})
	p.release = make(chan struct{})
	p.result = make(chan error, 1)
	go func() {
		p.result <- streampool.WithPool(context.Background(), func(ctx context.Context) error {
			p.ctx = ctx
			setup(ctx)
			close(ready)
			<-p.release
			return nil
		})
	}()
	<-ready
}

// close lets WithPool return and waits for its drain of the pool.
func (p *heldPool) close() error {
	close(p.release)
	return <-p.result
}

type streampoolDispatcher struct {
	pool     heldPool
	wave     streampool.Wave
	launcher streampool.Launcher[func()]
	// unlimited binds no limiter, whatever the capacity.
	unlimited bool
	// skim makes every body hand a result to a skimmer, so completed tasks
	// become skim work the producers process in their own Submit calls: the
	// library's backpressure when no limiter is bound.
	skim bool
}

func (d *streampoolDispatcher) name() string {
	switch {
	case d.unlimited && d.skim:
		return "streampool-unlimited-skim"
	case d.unlimited:
		return "streampool-unlimited"
	}
	return "streampool"
}
func (d *streampoolDispatcher) start(capacity int) {
	if d.unlimited {
		capacity = 0
	}
	d.pool.open(func(ctx context.Context) {
		d.wave = streampool.NewWave(ctx)
	})
	launcher := streampool.NewFnLauncher(
		func(_ context.Context, task func(), _ error) error {
			task()
			return nil
		})
	if d.skim {
		gather := streampool.NewFnSkimmer(func(context.Context, struct{}, error) error { return nil })
		launcher = streampool.NewFnLauncher(
			func(ctx context.Context, task func(), _ error) error {
				task()
				return gather.Submit(ctx, struct{}{})
			})
	}
	if capacity > 0 {
		launcher = launcher.WithLimits(streampool.NewSemaphore(capacity))
	}
	d.launcher = launcher.In(d.wave)
}
func (d *streampoolDispatcher) submit(_ context.Context, task func()) {
	_ = d.launcher.Submit(d.pool.ctx, task) //nolint:contextcheck // the held pool's ctx, not the harness's
}
func (d *streampoolDispatcher) drain() {
	_ = d.pool.close()
}
func (d *streampoolDispatcher) stop() {}
