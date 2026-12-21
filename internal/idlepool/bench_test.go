// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package idlepool_test

import (
	"fmt"
	"math"
	"math/rand/v2"
	"runtime"
	"runtime/metrics"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/petenewcomb/streampool/internal/dll"
	"github.com/petenewcomb/streampool/internal/gomaxprocs"
	"github.com/petenewcomb/streampool/internal/idlepool"
	"github.com/petenewcomb/streampool/internal/nbcq"
)

// pool is what the benchmark drives: one of the pools under test, or a
// reference.
type pool interface {
	take() (*member, bool)
	release(m *member)
	// remove ends m's life after its release, as a deadline flush would: it
	// marks m spent in place, and a later take drops it.
	remove(m *member) bool
	// adopt prepares m, made after a miss, to be held.
	adopt(m *member)
}

// arrayPool is the package's pool: an array of stacks that grows under
// contention. As in the funnel, a take drops the spent members it finds.
type arrayPool struct{ p *idlepool.Pool[*member] }

func (a arrayPool) take() (*member, bool) {
	for {
		m, ok := a.p.Take()
		if !ok {
			return nil, false
		}
		if m.lockLive() {
			return m, true
		}
	}
}

func (a arrayPool) release(m *member) {
	m.mu.Unlock()
	a.p.Release(m)
}

func (arrayPool) remove(m *member) bool { return m.markSpent() }
func (arrayPool) adopt(m *member)       { m.mu.Lock() }

// stackPool is one mutex and one stack: the array of stacks before it grows,
// kept here as a reference.
type stackPool struct {
	mu   sync.Mutex
	list dll.List[*member]
}

func (s *stackPool) take() (*member, bool) {
	for {
		s.mu.Lock()
		m := s.list.Front()
		if m == nil {
			s.mu.Unlock()
			return nil, false
		}
		s.list.Remove(m)
		s.mu.Unlock()
		if m.lockLive() {
			return m, true
		}
	}
}

func (s *stackPool) release(m *member) {
	m.mu.Unlock()
	s.mu.Lock()
	s.list.PushFront(m)
	s.mu.Unlock()
}

func (*stackPool) remove(m *member) bool { return m.markSpent() }
func (*stackPool) adopt(m *member)       { m.mu.Lock() }

// fifoPool reproduces the funnel's cache today (funnel.go:917-935): a lock-free
// FIFO queue, where a flush marks the member spent under its own mutex and
// leaves it in the queue, and the next taker discards it. The taker holds the
// member's mutex until it releases the member, as the funnel holds the
// instance mutex. It does not keep the exact rule; it is a cost reference.
type fifoPool struct {
	q nbcq.Queue[*member]
}

func newFIFOPool() *fifoPool {
	f := &fifoPool{}
	f.q.Init()
	return f
}

func (f *fifoPool) take() (*member, bool) {
	for {
		m, ok := f.q.TryPopFront()
		if !ok {
			return nil, false
		}
		if m.lockLive() {
			return m, true
		}
	}
}

func (f *fifoPool) release(m *member) {
	m.mu.Unlock()
	f.q.PushBack(m)
}

func (f *fifoPool) remove(m *member) bool { return m.markSpent() }
func (*fifoPool) adopt(m *member)         { m.mu.Lock() }

// localPool is the thread-local bound: a sync.Pool of members, which keeps
// them per processor and does not keep the exact rule. Removal works as in
// fifoPool. A member the garbage collector drops from the sync.Pool is lost
// without a removal, so peak-live can overcount.
type localPool struct {
	p sync.Pool
}

func (l *localPool) take() (*member, bool) {
	for {
		v := l.p.Get()
		if v == nil {
			return nil, false
		}
		if m := v.(*member); m.lockLive() {
			return m, true
		}
	}
}

func (l *localPool) release(m *member) {
	m.mu.Unlock()
	l.p.Put(m)
}

func (l *localPool) remove(m *member) bool { return m.markSpent() }
func (*localPool) adopt(m *member)         { m.mu.Lock() }

// lockLive locks m.mu and reports true if m is not spent; if it is, it
// unlocks m.mu and reports false.
func (m *member) lockLive() bool {
	m.mu.Lock()
	if m.spent {
		m.mu.Unlock()
		return false
	}
	return true
}

// markSpent ends m's life, waiting for its holder if it is held, and reports
// whether it was live.
func (m *member) markSpent() bool {
	m.mu.Lock()
	live := !m.spent
	m.spent = true
	m.mu.Unlock()
	return live
}

type holdKind int

const (
	holdNone     holdKind = iota
	holdCPU               // about a microsecond of computation
	holdBlocking          // a heavy-tailed sleep, median 1 ms
)

func (h holdKind) String() string {
	return [...]string{"none", "cpu", "blocking"}[h]
}

func (h holdKind) run(r *rand.Rand) {
	switch h {
	case holdNone:
	case holdCPU:
		x := 1.0
		for range 300 {
			x = math.Sqrt(x + 1)
		}
		sink.Store(math.Float64bits(x))
	case holdBlocking:
		// Lognormal, median 1 ms, sigma 1: p99 about 10 ms.
		d := time.Duration(math.Exp(r.NormFloat64()) * float64(time.Millisecond))
		time.Sleep(max(1, d))
	}
}

var sink atomic.Uint64

func ceilPow2(n int) int {
	w := 1
	for w < n {
		w <<= 1
	}
	return w
}

// busy runs on the processor for d without blocking.
func busy(d time.Duration) {
	for start := time.Now(); time.Since(start) < d; {
	}
}

// BenchmarkIdlePool runs gpp goroutines per processor (set the processors with
// -cpu), each looping take, hold, release, think. Think is CPU work outside
// the pool, standing in for what an operation does between its calls; it sets
// how hard the goroutines press on the pool. One release in removeEvery is
// followed by a removal, which forces later takes to miss and make new members.
// It reports the take and release latency, excluding the hold, at p50, p99 and
// max; the misses and the peak live count; and the time spent waiting for
// locks per operation.
//
// Holds that do not block run only at one goroutine per processor: the
// framework's start pacing keeps runnable goroutines near the processor count
// (docs/plan/intrinsic-resources.md), so more would model a state it prevents.
// Blocking holds run at every count, because goroutines that wake from a block
// are not paced.
func BenchmarkIdlePool(b *testing.B) {
	for _, impl := range []string{"array", "array-fixed", "stack", "fifo", "local"} {
		for _, hold := range []holdKind{holdNone, holdCPU, holdBlocking} {
			gpps := []int{1}
			thinks := []time.Duration{0, time.Microsecond, 4 * time.Microsecond,
				16 * time.Microsecond, 64 * time.Microsecond, 256 * time.Microsecond}
			if hold == holdBlocking {
				gpps = []int{1, 4, 16, 64}
				thinks = []time.Duration{0}
			}
			for _, gpp := range gpps {
				for _, think := range thinks {
					name := fmt.Sprintf("impl=%s/hold=%s/gpp=%d/think=%dus", impl, hold, gpp, think.Microseconds())
					b.Run(name, func(b *testing.B) {
						var p pool
						switch impl {
						case "array":
							p = arrayPool{new(idlepool.Pool[*member])}
						case "array-fixed":
							p = arrayPool{idlepool.NewFixed[*member](ceilPow2(runtime.GOMAXPROCS(0)))}
						case "stack":
							p = &stackPool{}
						case "fifo":
							p = newFIFOPool()
						default:
							p = &localPool{}
						}
						runLevelA(b, p, hold, gpp, think, 64)
					})
				}
			}
		}
	}
}

func runLevelA(b *testing.B, p pool, hold holdKind, gpp int, think time.Duration, removeEvery int) {
	b.Helper()
	// The testing package changes GOMAXPROCS between -cpu values in one
	// process; refresh the cached value, which caps the pool's growth.
	gomaxprocs.Refresh()
	goroutines := gpp * runtime.GOMAXPROCS(0)
	var (
		next       atomic.Int64
		live, peak atomic.Int64
		misses     atomic.Int64
		wg         sync.WaitGroup
		samplesByG = make([][]time.Duration, goroutines)
		hitsByG    = make([][]time.Duration, goroutines)
		opsPerG    = max(1, b.N/goroutines)
	)
	waitBefore := lockWait()
	b.ResetTimer()
	for g := range goroutines {
		wg.Go(func() {
			r := rand.New(rand.NewPCG(uint64(g), 2)) //nolint:gosec // test randomness
			samples := make([]time.Duration, 0, opsPerG)
			hits := make([]time.Duration, 0, opsPerG)
			for range opsPerG {
				start := time.Now()
				m, ok := p.take()
				if !ok {
					misses.Add(1)
					m = &member{id: int(next.Add(1))}
					p.adopt(m)
					n := live.Add(1)
					for old := peak.Load(); n > old && !peak.CompareAndSwap(old, n); old = peak.Load() {
					}
				}
				taken := time.Since(start)
				hold.run(r)
				start = time.Now()
				p.release(m)
				d := taken + time.Since(start)
				if r.IntN(removeEvery) == 0 && p.remove(m) {
					live.Add(-1)
				}
				samples = append(samples, d)
				if ok {
					hits = append(hits, d)
				}
				busy(think)
			}
			samplesByG[g] = samples
			hitsByG[g] = hits
		})
	}
	wg.Wait()
	b.StopTimer()
	wait := lockWait() - waitBefore
	all := slices.Concat(samplesByG...)
	slices.Sort(all)
	q := func(f float64) float64 { return float64(all[int(f*float64(len(all)-1))].Nanoseconds()) }
	b.ReportMetric(q(0.5), "p50-ns")
	b.ReportMetric(q(0.99), "p99-ns")
	b.ReportMetric(float64(all[len(all)-1].Nanoseconds()), "max-ns")
	// The hit quantiles leave out the operations whose Take missed, which
	// include making a new member.
	if hits := slices.Concat(hitsByG...); len(hits) > 0 {
		slices.Sort(hits)
		b.ReportMetric(float64(hits[int(0.99*float64(len(hits)-1))].Nanoseconds()), "hit-p99-ns")
		b.ReportMetric(float64(hits[len(hits)-1].Nanoseconds()), "hit-max-ns")
	}
	b.ReportMetric(float64(misses.Load())/float64(len(all)), "misses/op")
	b.ReportMetric(float64(peak.Load()), "peak-live")
	b.ReportMetric(wait/float64(len(all)), "lockwait-ns/op")
	if a, ok := p.(arrayPool); ok {
		st := a.p.Stats()
		n := float64(len(all))
		b.ReportMetric(float64(st.Steals.Load())/n, "steals/op")
		b.ReportMetric(float64(st.ReserveSteals.Load())/n, "reserve-steals/op")
		b.ReportMetric(float64(st.Collects.Load())/n, "collects/op")
		b.ReportMetric(float64(st.StacksRead.Load())/n, "stacksread/op")
		b.ReportMetric(float64(st.Moves.Load())/n, "moves/op")
		b.ReportMetric(float64(a.p.Width()), "width")
	}
}

// lockWait returns the runtime's total of the time goroutines have spent
// waiting for locks, in nanoseconds. It counts sync.Mutex and sync.RWMutex,
// and also the runtime's own locks, such as those of timers; those are the
// same for both pools, so the difference between pools is their mutexes.
func lockWait() float64 {
	s := []metrics.Sample{{Name: "/sync/mutex/wait/total:seconds"}}
	metrics.Read(s)
	return s[0].Value.Float64() * 1e9
}
