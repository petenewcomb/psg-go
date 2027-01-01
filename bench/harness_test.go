// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package bench

import (
	"context"
	"fmt"
	"math"
	"math/rand"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/HdrHistogram/hdrhistogram-go"
	"github.com/petenewcomb/streampool/bench/internal/shard"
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

// recorder collects per-task latencies into histograms with a fixed
// relative error ([hdrhistogram.Histogram], two significant digits: 1%).
// Tasks complete on many goroutines, so each records into a shard of its
// own choosing ([shard.Set]); recording is a bucket increment, with no buffer
// and no flush, so no task's recording ever stalls another's. The measured
// value (time.Since) is captured before the shard is acquired, so a wait for
// a shard never inflates it, and the shards count those waits so a run can
// report how often its recording contended.
type recorder struct {
	shards *shard.Set[recShard]
}

// Histogram geometry, in nanoseconds: 1 ns to 10 minutes, 1% error.
const (
	histLowest  = 1
	histHighest = int64(10 * time.Minute)
	histDigits  = 2
)

type recShard struct {
	dispatch *hdrhistogram.Histogram // enqueue -> body start (queue + backpressure wait)
	e2e      *hdrhistogram.Histogram // enqueue -> body done (end-to-end)
	// overshoot is how much longer than nominal each body took, from zero:
	// a body that took less than nominal is recorded as zero (only the
	// tail is reported). nominal and actual are the sums, for the means the
	// idle gap is computed from.
	overshoot       *hdrhistogram.Histogram
	nominal, actual time.Duration
	// maxDispatch and maxE2E are the exact maxima: a histogram's top value
	// is a bucket's, and the single worst task is the metric the tail story
	// is told against.
	maxDispatch, maxE2E time.Duration
	completed           int64
}

func newHistogram() *hdrhistogram.Histogram {
	return hdrhistogram.New(histLowest, histHighest, histDigits)
}

func newRecorder() *recorder {
	r := &recorder{shards: shard.New[recShard](max(runtime.GOMAXPROCS(-1)*4, 4))}
	for i := range r.shards.Len() {
		h := r.shards.Shard(i)
		*h.Value() = recShard{dispatch: newHistogram(), e2e: newHistogram(), overshoot: newHistogram()}
		h.Release()
	}
	return r
}

func (r *recorder) add(dispatchLat, e2eLat, nominal, actual time.Duration) {
	h := r.shards.Acquire()
	s := h.Value()
	recordClamped(s.dispatch, dispatchLat)
	recordClamped(s.e2e, e2eLat)
	recordClamped(s.overshoot, actual-nominal)
	s.nominal += nominal
	s.actual += actual
	s.maxDispatch = max(s.maxDispatch, dispatchLat)
	s.maxE2E = max(s.maxE2E, e2eLat)
	s.completed++
	h.Release()
}

// recordClamped records d into h, clamped to the histogram's range.
func recordClamped(h *hdrhistogram.Histogram, d time.Duration) {
	_ = h.RecordValue(min(max(int64(d), 0), histHighest)) // in range: cannot fail
}

// merged is a window's recorded latencies, folded across shards.
type merged struct {
	dispatch, e2e, overshoot *hdrhistogram.Histogram
	// maxDispatch and maxE2E are exact (see recShard).
	maxDispatch, maxE2E time.Duration
	// nominal and actual are the summed body durations, asked and taken.
	nominal, actual time.Duration
	completed       int64
	// recordings and contended count the recordings and those that waited
	// for their shard.
	recordings, contended uint64
}

// merge folds all shards for quantile extraction, with the exact maxima and
// the body-duration sums.
func (r *recorder) merge() merged {
	m := merged{dispatch: newHistogram(), e2e: newHistogram(), overshoot: newHistogram()}
	for i := range r.shards.Len() {
		h := r.shards.Shard(i)
		s := h.Value()
		m.dispatch.Merge(s.dispatch)
		m.e2e.Merge(s.e2e)
		m.overshoot.Merge(s.overshoot)
		m.maxDispatch = max(m.maxDispatch, s.maxDispatch)
		m.maxE2E = max(m.maxE2E, s.maxE2E)
		m.nominal += s.nominal
		m.actual += s.actual
		m.completed += s.completed
		h.Release()
	}
	m.recordings, m.contended = r.shards.Counts()
	return m
}

// quantileUs is h's value at quantile q (0..1), in microseconds.
func quantileUs(h *hdrhistogram.Histogram, q float64) float64 {
	return float64(h.ValueAtQuantile(q*100)) / 1e3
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
	run := func(d time.Duration, rec *recorder) { drive(makeDisp(), wl, bd, p, d, rec) }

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
	dispatch, e2e := m.dispatch, m.e2e
	maxDispatch, maxE2E := m.maxDispatch.Seconds()*1e6, m.maxE2E.Seconds()*1e6 // microseconds
	n := m.completed
	if n == 0 {
		b.Fatal("no tasks completed")
	}
	tasks := float64(n)
	meanNominal := m.nominal.Seconds() * 1e6 / tasks // microseconds
	meanActual := m.actual.Seconds() * 1e6 / tasks

	b.ReportMetric(tasks/elapsed.Seconds(), "tasks/sec")
	b.ReportMetric(quantileUs(dispatch, 0.50), "p50-dispatch-us")
	b.ReportMetric(quantileUs(dispatch, 0.99), "p99-dispatch-us")
	b.ReportMetric(quantileUs(dispatch, 0.999), "p99.9-dispatch-us")
	b.ReportMetric(maxDispatch, "max-dispatch-us")
	b.ReportMetric(quantileUs(e2e, 0.50), "p50-e2e-us")
	b.ReportMetric(quantileUs(e2e, 0.99), "p99-e2e-us")
	b.ReportMetric(quantileUs(e2e, 0.999), "p99.9-e2e-us")
	b.ReportMetric(maxE2E, "max-e2e-us")
	b.ReportMetric(meanNominal, "mean-nominal-us")
	b.ReportMetric(meanActual-meanNominal, "mean-overshoot-us")
	b.ReportMetric(quantileUs(m.overshoot, 0.99), "p99-overshoot-us")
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
	b.ReportMetric(float64(m.contended)/float64(m.recordings), "rec-contended/task")
}

// drive starts disp, has p's producers submit tasks to it for d, and then drains
// and stops it. rec records the tasks' latencies; nil records nothing.
func drive(disp dispatcher, wl workload, bd body, p pd, d time.Duration, rec *recorder) {
	ctx := context.Background()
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

// benchWorkloads, benchBodies and benchSweep are what the comparisons run:
// everything, but in CI (which sets the variable CI) one small case for each body.
// CI needs to know that the benchmarks run, and its machines are no place to
// measure. The kernel body is left out there: a race build drops many of its pooled
// timers, and with them it runs out of file descriptors.
func benchWorkloads() []workload {
	if inCI {
		return workloads[2:3]
	}
	return workloads
}

func benchBodies() []body {
	if inCI {
		return bodies[:2]
	}
	return bodies
}

func benchSweep(bd body) []pd {
	if inCI {
		return pdSweep(bd)[1:2]
	}
	return pdSweep(bd)
}

var inCI = os.Getenv("CI") != ""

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
	for _, wl := range benchWorkloads() {
		for _, bd := range benchBodies() {
			for _, p := range benchSweep(bd) {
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
	for _, wl := range benchWorkloads() {
		for _, bd := range benchBodies() {
			for _, p := range benchSweep(bd) {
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
