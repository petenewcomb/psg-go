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
	// mu and spent let the tests end a member's life while it is idle, as a
	// deadline flush ends a funnel instance's (funnel.go:1045-1049): the member
	// is marked spent in place, and a take that finds it drops it.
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

// TestStealFindsEveryStack releases members onto many stacks and checks that,
// with no concurrent releases or held locks, takes find every member, spares
// and reserves, before they miss.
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
			require.Len(t, seen, n)
		})
	}
}

// TestDrain checks that Drain takes every member, reserves included, and
// leaves the pool empty.
func TestDrain(t *testing.T) {
	for _, width := range []int{1, 8} {
		chk := require.New(t)
		p := idlepool.NewFixed[*member](width)
		const n = 64
		var wg sync.WaitGroup
		for i := range n {
			wg.Go(func() { p.Release(&member{id: i}) })
		}
		wg.Wait()
		seen := map[int]bool{}
		p.Drain(func(m *member) { seen[m.id] = true })
		chk.Len(seen, n)
		_, ok := p.Take()
		chk.False(ok)
		p.Drain(func(*member) { t.Fatal("Drain of an empty pool called f") })
	}
}

// TestGrowth checks that contention grows the pool and that members released
// before the growth are still found. The pool starts with more members than
// goroutines, so that the list is never empty and every Take and Release
// takes the lock; with only the reserve slot in use, the lock sees too little
// contention to grow the pool.
func TestGrowth(t *testing.T) {
	if runtime.GOMAXPROCS(0) < 2 {
		t.Skip("growth needs contention between processors")
	}
	chk := require.New(t)
	var p idlepool.Pool[*member]
	for i := range 8 * runtime.GOMAXPROCS(0) {
		p.Release(&member{id: -1 - i})
	}
	// Contention comes by chance: on a busy machine one round may have none.
	for deadline := time.Now().Add(10 * time.Second); p.Stats().Growths.Load() == 0; {
		chk.True(time.Now().Before(deadline), "the pool did not grow")
		runChurn(t, &p, 4*runtime.GOMAXPROCS(0), 50*time.Millisecond, 0)
	}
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
// misses, and members are marked spent now and then as a deadline flush would.
// With one stack, the number of live members must never exceed the peak number
// of goroutines between entering Take and leaving Release. With more stacks
// the bound is approximate, and the test logs the largest excess over that
// peak plus the number of stacks less one.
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
			t.Logf("excess=%d width=%d misses=%d steals=%d reserveSteals=%d moves=%d growths=%d",
				excess, p.Width(), p.Stats().Misses.Load(), p.Stats().Steals.Load(),
				p.Stats().ReserveSteals.Load(), p.Stats().Moves.Load(), p.Stats().Growths.Load())
		})
	}
}

// runChurn runs goroutines that take, hold briefly and release members of p
// for the given duration. A holder holds the member's mutex, as the funnel
// holds an instance's. One time in removeEvery, a goroutine ends the life of
// the member it just released, waiting for its mutex as a deadline flush
// waits; a take drops the spent members it finds. It returns the largest
// excess of the live count over the peak concurrency plus the number of stacks
// less one.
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
				var m *member
				ok := false
				for {
					if m, ok = p.Take(); !ok || m.lockLive() {
						break
					}
				}
				if !ok {
					m = &member{id: int(nextID.Add(1))}
					m.mu.Lock()
					n := live.Add(1) - (peak.Load() + int64(p.Width()-1))
					for old := excess.Load(); n > old && !excess.CompareAndSwap(old, n); old = excess.Load() {
					}
				}
				for range r.IntN(64) {
					runtime.Gosched()
				}
				m.mu.Unlock()
				p.Release(m)
				if removeEvery > 0 && r.IntN(removeEvery) == 0 && m.markSpent() {
					live.Add(-1)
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

func TestIdle(t *testing.T) {
	var p idlepool.Pool[*member]
	if p.Idle() {
		t.Fatal("an empty pool reports an idle member")
	}
	m := &member{}
	p.Release(m)
	if !p.Idle() {
		t.Fatal("a pool with a released member reports none idle")
	}
	if got, ok := p.Take(); !ok || got != m {
		t.Fatal("take missed the released member")
	}
	if p.Idle() {
		t.Fatal("an emptied pool reports an idle member")
	}
}
