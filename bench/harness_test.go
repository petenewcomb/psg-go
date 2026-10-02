// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package bench

import (
	"context"
	"fmt"
	"math"
	"math/rand"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/influxdata/tdigest"
)

// body is how a task occupies its slot for its nominal duration. The
// bodies differ in what ends them, which is what a system under test can
// disturb (docs/plan/bench-body-fidelity.md):
//
//   - sleep ends when the Go scheduler services its timer, up to a
//     millisecond late, sooner the busier the scheduler is;
//   - work ends when it has done a fixed amount of computation, however long
//     that takes, and occupies a processor while it runs: a descheduled or
//     slowed body takes longer, but does the same work;
//   - kernel (Linux) ends on a kernel timer's expiry, delivered through the
//     runtime's poller as a socket's readiness is.
//
// A conclusion that holds under every body is about the system under test;
// one that holds under a single body is about that body's wake path.
type body struct {
	name string
	run  func(nominal time.Duration)
	// cpuBound bodies occupy a processor each, so their cells take half the
	// processors as capacity and leave the rest to producers and workers.
	cpuBound bool
}

var bodies = []body{
	{name: "sleep", run: time.Sleep},
	{name: "work", run: work, cpuBound: true},
}

// work does the computation that takes nominal on an idle processor at the
// calibrated rate. The rate depends on the processor's clock, which the
// operating system can change during a run unless it pins the frequency; each
// cell reports the rate it ran with (work-iter/us).
func work(nominal time.Duration) {
	n := int64(nominal.Seconds() * 1e6 * workRate())
	x := 0.0
	for range n {
		x = math.Sqrt(x + 33)
	}
	workSink.Store(math.Float64bits(x))
}

// workSink keeps the computation from being optimized away.
var workSink atomic.Uint64

// workRate is the work loop's iterations per microsecond on one idle processor,
// the best of several timed runs, measured once per process.
var workRate = sync.OnceValue(func() float64 {
	const window = 20 * time.Millisecond
	best := 0.0
	for range 5 {
		var n int64
		x := 0.0
		start := time.Now()
		for time.Since(start) < window {
			for range 1000 {
				x = math.Sqrt(x + 33)
			}
			n += 1000
		}
		workSink.Store(math.Float64bits(x))
		best = max(best, float64(n)/float64(time.Since(start).Microseconds()))
	}
	return best
})

// benchTask carries one task's per-dispatch state (enqueue stamp, nominal duration, body,
// recorder). It is pooled and its run method value is bound once, so the harness submits
// a reused callback instead of allocating a fresh closure per task — that per-task closure
// is a constant cost every SUT pays, and it would otherwise floor allocs/task at ~1,
// masking a framework's true (near-zero) per-dispatch allocation. do() self-returns the
// task to the pool after running.
type benchTask struct {
	enqueue time.Time
	nominal time.Duration
	body    func(nominal time.Duration)
	rec     *recorder
	run     func()
}

var benchTaskPool = sync.Pool{New: func() any { return new(benchTask) }}

func (t *benchTask) do() {
	start := time.Now()
	t.body(t.nominal)
	done := time.Now()
	if t.rec != nil {
		t.rec.add(start.Sub(t.enqueue), done.Sub(t.enqueue), t.nominal, done.Sub(start))
	}
	benchTaskPool.Put(t)
}

// workload describes the per-task blocking-I/O cost. Durations are drawn from a
// lognormal distribution (median * exp(sigma*N(0,1))), the standard model for a
// heavy right tail: most tasks are quick, a few are very slow. cap clamps the
// worst case so a single draw can't stall the whole window.
type workload struct {
	name   string
	median time.Duration
	sigma  float64 // tail heaviness: ~0.5 light, ~2.0 heavy
	cap    time.Duration
}

func (w workload) sample(rng *rand.Rand) time.Duration {
	d := float64(w.median) * math.Exp(w.sigma*rng.NormFloat64())
	if d > float64(w.cap) {
		d = float64(w.cap)
	}
	if d < 0 {
		d = 0
	}
	return time.Duration(d)
}

// dispatcher abstracts a system-under-test. The harness drives every framework
// (and baseline) through this one interface so the comparison is apples-to-apples:
// the producer stamps the enqueue time, submit hands the body off (blocking under
// backpressure — that wait IS part of the measured latency), the body occupies
// its slot for a heavy-tailed nominal duration, and drain waits for everything
// in flight to finish.
type dispatcher interface {
	// name is the label reported in benchmark output.
	name() string
	// start brings the system up with the given concurrency capacity (the max
	// number of task bodies allowed to run at once; ignored by unbounded).
	start(capacity int)
	// submit schedules task for execution, blocking if the system applies
	// backpressure at capacity. task runs the body exactly once.
	submit(ctx context.Context, task func())
	// drain blocks until all submitted tasks have completed.
	drain()
	// stop tears the system down (after drain).
	stop()
}

// recorder collects per-task latencies into sharded t-digests (streaming
// quantiles, bounded memory). Tasks complete on many goroutines, so adds shard by
// an atomic counter; each shard's digest is mutex-guarded. The measured value
// (time.Since) is captured before the lock, so lock contention never inflates it.
type recorder struct {
	shards    []*recShard
	counter   atomic.Uint64
	completed atomic.Int64
}

type recShard struct {
	mu       sync.Mutex
	dispatch *tdigest.TDigest // enqueue -> body start (queue + backpressure wait)
	e2e      *tdigest.TDigest // enqueue -> body done (end-to-end)
	// overshoot is how much longer than nominal each body took; nominal and
	// actual are the sums, for the means the idle gap is computed from.
	overshoot       *tdigest.TDigest
	nominal, actual time.Duration
	// maxDispatch and maxE2E are the exact maxima: a digest's top quantile
	// is an estimate, and the single worst task is the metric the tail
	// story is told against.
	maxDispatch, maxE2E float64
}

func newRecorder() *recorder {
	n := runtime.GOMAXPROCS(-1) * 4
	if n < 4 {
		n = 4
	}
	r := &recorder{shards: make([]*recShard, n)}
	for i := range r.shards {
		r.shards[i] = &recShard{dispatch: tdigest.New(), e2e: tdigest.New(), overshoot: tdigest.New()}
	}
	return r
}

func (r *recorder) add(dispatchLat, e2eLat, nominal, actual time.Duration) {
	s := r.shards[r.counter.Add(1)%uint64(len(r.shards))]
	d, e := dispatchLat.Seconds()*1e6, e2eLat.Seconds()*1e6 // microseconds
	o := (actual - nominal).Seconds() * 1e6
	s.mu.Lock()
	s.dispatch.Add(d, 1)
	s.e2e.Add(e, 1)
	s.overshoot.Add(o, 1)
	s.nominal += nominal
	s.actual += actual
	s.maxDispatch = max(s.maxDispatch, d)
	s.maxE2E = max(s.maxE2E, e)
	s.mu.Unlock()
	r.completed.Add(1)
}

// merged is a window's recorded latencies, folded across shards.
type merged struct {
	dispatch, e2e, overshoot *tdigest.TDigest
	// maxDispatch and maxE2E are exact (see recShard).
	maxDispatch, maxE2E float64
	// nominal and actual are the summed body durations, asked and taken.
	nominal, actual time.Duration
}

// merge folds all shards for quantile extraction, with the exact maxima and
// the body-duration sums.
func (r *recorder) merge() merged {
	m := merged{dispatch: tdigest.New(), e2e: tdigest.New(), overshoot: tdigest.New()}
	for _, s := range r.shards {
		s.mu.Lock()
		m.dispatch.Merge(s.dispatch)
		m.e2e.Merge(s.e2e)
		m.overshoot.Merge(s.overshoot)
		m.maxDispatch = max(m.maxDispatch, s.maxDispatch)
		m.maxE2E = max(m.maxE2E, s.maxE2E)
		m.nominal += s.nominal
		m.actual += s.actual
		s.mu.Unlock()
	}
	return m
}

// pd is one point in the P:D sweep: P producer goroutines offering load against a
// system whose body concurrency is capped at D.
type pd struct {
	regime    string
	producers int
	capacity  int
}

const (
	warmupDuration  = 300 * time.Millisecond
	measureDuration = 1500 * time.Millisecond
)

// runComparison runs one (dispatcher, workload, body, pd) point: warm up, then
// drive P producers for a fixed window, recording dispatch + end-to-end latency
// and each body's nominal and actual duration, and report the tail metrics plus
// throughput, allocations, and peak goroutines.
//
// saturated says every slot is always inside a body or waiting for the next
// one (a bounded system at or past capacity). Then tasks/sec = capacity /
// (mean actual body + idle gap), so the run also reports the idle gap — the
// time from one body's end to the next body's start on a slot, the system's
// own cost, independent of the body — and the throughput normalized to the
// nominal body: capacity / (mean nominal body + idle gap).
func runComparison(b *testing.B, makeDisp func() dispatcher, wl workload, bd body, p pd, saturated bool) {
	b.Helper()
	ctx := context.Background()

	run := func(d time.Duration, rec *recorder) {
		disp := makeDisp()
		disp.start(p.capacity)
		var wg sync.WaitGroup
		stop := make(chan struct{})
		for i := 0; i < p.producers; i++ {
			wg.Add(1)
			go func(seed int64) {
				defer wg.Done()
				rng := rand.New(rand.NewSource(seed)) //nolint:gosec // deterministic, non-crypto
				for {
					select {
					case <-stop:
						return
					default:
					}
					t := benchTaskPool.Get().(*benchTask)
					if t.run == nil { // bind once per pooled object (preserved across Put/Get)
						t.run = t.do
					}
					t.enqueue = time.Now()
					t.nominal = wl.sample(rng)
					t.body = bd.run
					t.rec = rec
					disp.submit(ctx, t.run)
				}
			}(int64(i) + 1)
		}
		time.Sleep(d)
		close(stop)
		wg.Wait()
		disp.drain()
		disp.stop()
	}

	// Warm up (pools, GC, allocator) without recording.
	run(warmupDuration, nil)

	// Measured window.
	rec := newRecorder()
	peak := newGoroutinePeak()
	var ms0, ms1 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&ms0)
	b.ResetTimer()
	cpu0 := processCPU()
	start := time.Now()
	run(measureDuration, rec)
	elapsed := time.Since(start)
	cpu := processCPU() - cpu0
	b.StopTimer()
	runtime.ReadMemStats(&ms1)
	peak.stop()

	m := rec.merge()
	dispatch, e2e, maxDispatch, maxE2E := m.dispatch, m.e2e, m.maxDispatch, m.maxE2E
	n := rec.completed.Load()
	if n == 0 {
		b.Fatal("no tasks completed")
	}
	tasks := float64(n)
	meanNominal := m.nominal.Seconds() * 1e6 / tasks // microseconds
	meanActual := m.actual.Seconds() * 1e6 / tasks

	b.ReportMetric(tasks/elapsed.Seconds(), "tasks/sec")
	b.ReportMetric(dispatch.Quantile(0.50), "p50-dispatch-us")
	b.ReportMetric(dispatch.Quantile(0.99), "p99-dispatch-us")
	b.ReportMetric(dispatch.Quantile(0.999), "p99.9-dispatch-us")
	b.ReportMetric(maxDispatch, "max-dispatch-us")
	b.ReportMetric(e2e.Quantile(0.50), "p50-e2e-us")
	b.ReportMetric(e2e.Quantile(0.99), "p99-e2e-us")
	b.ReportMetric(e2e.Quantile(0.999), "p99.9-e2e-us")
	b.ReportMetric(maxE2E, "max-e2e-us")
	b.ReportMetric(meanNominal, "mean-nominal-us")
	b.ReportMetric(meanActual-meanNominal, "mean-overshoot-us")
	b.ReportMetric(m.overshoot.Quantile(0.99), "p99-overshoot-us")
	if saturated {
		gap := float64(p.capacity)*elapsed.Seconds()*1e6/tasks - meanActual
		b.ReportMetric(gap, "idle-gap-us")
		b.ReportMetric(float64(p.capacity)*1e6/(meanNominal+gap), "norm-tasks/sec")
	}
	b.ReportMetric(float64(ms1.Mallocs-ms0.Mallocs)/tasks, "allocs/task")
	b.ReportMetric(cpu.Seconds()*1e6/tasks, "cpu-us/task")
	if bd.cpuBound {
		b.ReportMetric(workRate(), "work-iter/us")
	}
	b.ReportMetric(cpu.Seconds()/elapsed.Seconds(), "cpu-util")
	b.ReportMetric(backgroundCPU(elapsed).Seconds()/cpu.Seconds(), "bg-share")
	b.ReportMetric(float64(ms1.TotalAlloc-ms0.TotalAlloc)/tasks, "B/task")
	b.ReportMetric(float64(peak.max()), "peak-goroutines")
}

// processCPU is the CPU time the process has used, user and system. Over a
// window, divided by tasks, it is what each task cost the process, whether or
// not the processors were saturated.
func processCPU() time.Duration {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		panic(err)
	}
	return time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
}

// backgroundCPU is the CPU the process uses over d with nothing to dispatch: the
// harness's own sampler, sysmon, timers. It is measured once per GOMAXPROCS, in
// an idle window as long as a measured one. Its share of a cell's CPU (bg-share)
// says how far that cell's cpu-us/task is the tasks' cost: the background grows
// with activity, so it cannot simply be subtracted, but where its idle share is
// small the tasks' cost dominates.
func backgroundCPU(d time.Duration) time.Duration {
	procs := runtime.GOMAXPROCS(0)
	backgroundMu.Lock()
	defer backgroundMu.Unlock()
	rate, ok := backgroundRate[procs]
	if !ok {
		peak := newGoroutinePeak()
		cpu0 := processCPU()
		time.Sleep(measureDuration)
		rate = float64(processCPU()-cpu0) / float64(measureDuration)
		peak.stop()
		backgroundRate[procs] = rate
	}
	return time.Duration(rate * float64(d))
}

var (
	backgroundMu   sync.Mutex
	backgroundRate = map[int]float64{}
)

// goroutinePeak samples runtime.NumGoroutine() over the window and tracks the max,
// the scalability signal that separates bounded pools from unbounded goroutines.
type goroutinePeak struct {
	peak atomic.Int64
	done chan struct{}
	wg   sync.WaitGroup
}

func newGoroutinePeak() *goroutinePeak {
	g := &goroutinePeak{done: make(chan struct{})}
	g.wg.Add(1)
	go func() {
		defer g.wg.Done()
		t := time.NewTicker(5 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-g.done:
				return
			case <-t.C:
				if n := int64(runtime.NumGoroutine()); n > g.peak.Load() {
					g.peak.Store(n)
				}
			}
		}
	}()
	return g
}

func (g *goroutinePeak) stop()      { close(g.done); g.wg.Wait() }
func (g *goroutinePeak) max() int64 { return g.peak.Load() }

// workloads is the blocking-I/O matrix. Heavy tail is the headline; the light tail
// is a control showing the systems converge when there is no tail to absorb.
var workloads = []workload{
	{name: "heavytail", median: 100 * time.Microsecond, sigma: 2.0, cap: 50 * time.Millisecond},
	{name: "lighttail", median: 100 * time.Microsecond, sigma: 0.5, cap: 50 * time.Millisecond},
	// short bodies make the framework's own time dominate.
	{name: "short", median: 2 * time.Microsecond, sigma: 0.5, cap: time.Millisecond},
	// long bodies outlast a scheduler time slice, so CPU-bound ones are preempted
	// and resume in later slices.
	{name: "long", median: 20 * time.Millisecond, sigma: 0.5, cap: 200 * time.Millisecond},
}

// pdSweep covers underload -> balanced -> overload relative to the capacity
// the body allows: GOMAXPROCS, or half of it for a body that occupies a
// processor. With GOMAXPROCS=1 (go test -cpu 1) every cell has capacity 1.
func pdSweep(bd body) []pd {
	c := runtime.GOMAXPROCS(-1)
	if bd.cpuBound {
		c = max(1, c/2)
	}
	return []pd{
		{regime: "underload", producers: max(1, c/2), capacity: c},
		{regime: "balanced", producers: c, capacity: c},
		{regime: "overload", producers: 4 * c, capacity: c},
		{regime: "heavy-overload", producers: 16 * c, capacity: c},
	}
}

// saturated reports whether p keeps every slot of a bounded system occupied.
func (p pd) saturated() bool { return p.producers >= p.capacity }

// dispatchers is the lineup. Baselines first; external frameworks register here.
var dispatchers = []struct {
	label   string
	bounded bool // honors the capacity: its saturated cells report an idle gap
	make    func() dispatcher
}{
	{"inline", false, func() dispatcher { return &inlineDispatcher{} }},
	{"unbounded", false, func() dispatcher { return &unboundedDispatcher{} }},
	{"chan-semaphore", true, func() dispatcher { return &semaphoreDispatcher{} }},
	{"naive-pool", true, func() dispatcher { return &naivePoolDispatcher{} }},
	{"streampool", true, func() dispatcher { return &streampoolDispatcher{} }},
	// No limiter. elastic-pool is the control with backpressure (a buffered
	// channel and demand-spawned workers: the executor's shape without the
	// library); streampool-unlimited is what dispatch costs apart from the
	// permit pool.
	{"elastic-pool", false, func() dispatcher { return &elasticPoolDispatcher{} }},
	{"streampool-unlimited", false, func() dispatcher { return &streampoolDispatcher{unlimited: true} }},
	{"streampool-unlimited-skim", false, func() dispatcher { return &streampoolDispatcher{unlimited: true, skim: true} }},
}

// procSwitchPeriod is how often BenchmarkDispatchProcSwitch changes GOMAXPROCS:
// several times per cell, faster than a cache that follows GOMAXPROCS about once
// a second can keep up with.
const procSwitchPeriod = 250 * time.Millisecond

// BenchmarkDispatchProcSwitch is BenchmarkDispatch's balanced and overload cells
// while GOMAXPROCS changes between one processor and the run's value every
// procSwitchPeriod, as a program that sets it, or a container whose CPU limit
// changes, makes it do. It measures what such changes cost a dispatcher.
func BenchmarkDispatchProcSwitch(b *testing.B) {
	base := runtime.GOMAXPROCS(0)
	for _, wl := range workloads {
		for _, bd := range bodies {
			for _, p := range pdSweep(bd) {
				if p.regime != "balanced" && p.regime != "overload" {
					continue
				}
				for _, sut := range dispatchers {
					name := fmt.Sprintf("procswitch=%v/workload=%s/body=%s/regime=%s/P=%d/D=%d/sut=%s",
						procSwitchPeriod, wl.name, bd.name, p.regime, p.producers, p.capacity, sut.label)
					b.Run(name, func(b *testing.B) {
						stop := make(chan struct{})
						switched := make(chan struct{})
						go func() {
							defer close(switched)
							ticker := time.NewTicker(procSwitchPeriod)
							defer ticker.Stop()
							for procs := 1; ; procs = 1 + base - procs {
								select {
								case <-stop:
									runtime.GOMAXPROCS(base)
									return
								case <-ticker.C:
									runtime.GOMAXPROCS(procs)
								}
							}
						}()
						defer func() {
							close(stop)
							<-switched
						}()
						runComparison(b, sut.make, wl, bd, p, sut.bounded && p.saturated())
					})
				}
			}
		}
	}
}

// BenchmarkDispatch is the head-to-head matrix: dispatcher × workload × body ×
// P:D regime.
func BenchmarkDispatch(b *testing.B) {
	for _, wl := range workloads {
		for _, bd := range bodies {
			for _, p := range pdSweep(bd) {
				for _, sut := range dispatchers {
					name := fmt.Sprintf("workload=%s/body=%s/regime=%s/P=%d/D=%d/sut=%s",
						wl.name, bd.name, p.regime, p.producers, p.capacity, sut.label)
					b.Run(name, func(b *testing.B) {
						runComparison(b, sut.make, wl, bd, p, sut.bounded && p.saturated())
					})
				}
			}
		}
	}
}
