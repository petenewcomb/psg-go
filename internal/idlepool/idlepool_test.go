// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package idlepool_test

import (
	"math/rand/v2"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/petenewcomb/streampool/internal/idlepool"
	"github.com/stretchr/testify/require"
)

type member struct {
	idlepool.Links[*member]
	id int
	// mu and spent are used only by the benchmark's reference pools, which
	// mark a removed member spent in place, as the funnel's instance mutex and
	// accumulator do (funnel.go:917-935).
	mu    sync.Mutex
	spent bool
}

func TestTakeIsNewestFirst(t *testing.T) {
	chk := require.New(t)
	var p idlepool.Pool[*member]
	_, ok := p.Take()
	chk.False(ok)
	a, b := &member{id: 1}, &member{id: 2}
	p.Release(a)
	p.Release(b)
	got, ok := p.Take()
	chk.True(ok)
	chk.Same(b, got)
	got, ok = p.Take()
	chk.True(ok)
	chk.Same(a, got)
	_, ok = p.Take()
	chk.False(ok)
}

func TestRemove(t *testing.T) {
	for _, width := range []int{1, 4} {
		chk := require.New(t)
		p := idlepool.NewFixed[*member](width)
		a, b := &member{id: 1}, &member{id: 2}
		p.Release(a)
		p.Release(b)
		chk.True(p.Remove(a))
		chk.False(p.Remove(a), "a member already removed is not idle")
		if width == 1 {
			// With more stacks, b can be another stack's reserve, which Take
			// does not steal.
			got, ok := p.Take()
			chk.True(ok)
			chk.Same(b, got)
			chk.False(p.Remove(b), "a held member is not idle")
		} else {
			chk.True(p.Remove(b))
		}
		_, ok := p.Take()
		chk.False(ok)
	}
}

// TestStealFindsEveryStack releases members onto many stacks and checks that,
// with no concurrent releases, takes find every member except at most one
// reserve per other stack before they miss.
func TestStealFindsEveryStack(t *testing.T) {
	for _, tc := range []struct {
		name string
		pool *idlepool.Pool[*member]
	}{
		{"width8", idlepool.NewFixed[*member](8)},
		{"width128", idlepool.NewFixed[*member](128)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := tc.pool
			n := 8 * p.Width()
			var wg sync.WaitGroup
			for i := range n {
				wg.Go(func() { p.Release(&member{id: i}) })
			}
			wg.Wait()
			seen := map[int]bool{}
			for {
				m, ok := p.Take()
				if !ok {
					break
				}
				seen[m.id] = true
			}
			require.GreaterOrEqual(t, len(seen), n-(p.Width()-1))
		})
	}
}

// TestGrowth checks that contention grows the pool and that members released
// before the growth are still found.
func TestGrowth(t *testing.T) {
	if runtime.GOMAXPROCS(0) < 2 {
		t.Skip("growth needs contention between processors")
	}
	chk := require.New(t)
	var p idlepool.Pool[*member]
	p.Release(&member{id: -1})
	runChurn(t, &p, 4*runtime.GOMAXPROCS(0), 50*time.Millisecond, 0)
	chk.Positive(p.Stats().Growths.Load())
	chk.Greater(p.Width(), 1)
	seen := 0
	for {
		if _, ok := p.Take(); !ok {
			break
		}
		seen++
	}
	chk.Positive(seen)
}

// TestPromise runs the pool under churn: a member is made only when Take
// misses, and members are removed now and then as a deadline flush would. With
// one stack, the number of live members must never exceed the peak number of
// goroutines between entering Take and leaving Release. With more stacks the
// bound is approximate, and the test logs the largest excess over that peak
// plus the number of stacks less one.
func TestPromise(t *testing.T) {
	for _, tc := range []struct {
		name  string
		pool  func() *idlepool.Pool[*member]
		exact bool
	}{
		{"grows", func() *idlepool.Pool[*member] { return new(idlepool.Pool[*member]) }, false},
		{"width1", func() *idlepool.Pool[*member] { return idlepool.NewFixed[*member](1) }, true},
		{"width8", func() *idlepool.Pool[*member] { return idlepool.NewFixed[*member](8) }, false},
		{"width64", func() *idlepool.Pool[*member] { return idlepool.NewFixed[*member](64) }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := tc.pool()
			duration := 300 * time.Millisecond
			if testing.Short() {
				duration = 50 * time.Millisecond
			}
			excess := runChurn(t, p, 4*runtime.GOMAXPROCS(0), duration, 8)
			if tc.exact {
				require.LessOrEqual(t, excess, int64(0), "live members exceeded peak concurrency")
			}
			t.Logf("excess=%d width=%d misses=%d steals=%d moves=%d growths=%d", excess, p.Width(),
				p.Stats().Misses.Load(), p.Stats().Steals.Load(),
				p.Stats().Moves.Load(), p.Stats().Growths.Load())
		})
	}
}

// runChurn runs goroutines that take, hold briefly and release members of p
// for the given duration. One goroutine in removeEvery takes a member out of
// the pool for good, if it is idle. It returns the largest excess of the live
// count over the peak concurrency plus the number of stacks less one.
func runChurn(t *testing.T, p *idlepool.Pool[*member], goroutines int, duration time.Duration, removeEvery int) int64 {
	t.Helper()
	var (
		inFlight, peak, live atomic.Int64
		excess               atomic.Int64
		nextID               atomic.Int64
		stop                 atomic.Bool
		wg                   sync.WaitGroup
	)
	enter := func() {
		n := inFlight.Add(1)
		for {
			old := peak.Load()
			if n <= old || peak.CompareAndSwap(old, n) {
				break
			}
		}
	}
	for g := range goroutines {
		wg.Go(func() {
			r := rand.New(rand.NewPCG(uint64(g), 1)) //nolint:gosec // test randomness
			for !stop.Load() {
				enter()
				m, ok := p.Take()
				if !ok {
					m = &member{id: int(nextID.Add(1))}
					n := live.Add(1) - (peak.Load() + int64(p.Width()-1))
					for old := excess.Load(); n > old && !excess.CompareAndSwap(old, n); old = excess.Load() {
					}
				}
				for range r.IntN(64) {
					runtime.Gosched()
				}
				if removeEvery > 0 && r.IntN(removeEvery) == 0 {
					// End the life of the member just used, or of none.
					p.Release(m)
					if p.Remove(m) {
						live.Add(-1)
					}
				} else {
					p.Release(m)
				}
				inFlight.Add(-1)
			}
		})
	}
	time.Sleep(duration)
	stop.Store(true)
	wg.Wait()
	return excess.Load()
}
