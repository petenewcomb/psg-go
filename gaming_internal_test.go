// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"os"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Gaming cases (PN 2026-12-06): shapes that try to build unbounded work past
// the backpressure. Each runs at two sizes and reports its peak outstanding
// work (submitted, not yet finished) and peak goroutines; a peak that grows
// with n is a hole, one that stays flat is bounded.

type gameMeter struct {
	live, peak, peakG atomic.Int64
}

func (m *gameMeter) in() {
	v := m.live.Add(1)
	for p := m.peak.Load(); v > p && !m.peak.CompareAndSwap(p, v); p = m.peak.Load() {
	}
	g := int64(runtime.NumGoroutine())
	for p := m.peakG.Load(); g > p && !m.peakG.CompareAndSwap(p, g); p = m.peakG.Load() {
	}
}

func (m *gameMeter) out() { m.live.Add(-1) }

const gameWork = 200 * time.Microsecond

func runGame(t *testing.T, name string, game func(t *testing.T, ctx context.Context, n int, m *gameMeter)) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		var peaks [2]int64
		for i, n := range []int{200, 2000} {
			m := &gameMeter{}
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			inScope(t, ctx, func(ctx context.Context) { game(t, ctx, n, m) })
			cancel()
			peaks[i] = m.peak.Load()
			t.Logf("n=%d peak outstanding=%d peak goroutines=%d", n, m.peak.Load(), m.peakG.Load())
		}
		if peaks[1] > 4*peaks[0]+16 {
			t.Logf("GROWS WITH n: unbounded by backpressure")
		} else {
			t.Logf("flat: bounded")
		}
	})
}

// TestGaming runs only with STREAMPOOL_GAMING=1: it is a measurement, not
// a gate (results 2026-12-06 in WORKING_NOTES "GAMING CASES").
func TestGaming(t *testing.T) {
	if os.Getenv("STREAMPOOL_GAMING") == "" {
		t.Skip("set STREAMPOOL_GAMING=1 to run the gaming cases")
	}
	// control: a producer task submits n values to a slow skimmer.
	runGame(t, "control-producer-to-slow-skimmer", func(t *testing.T, ctx context.Context, n int, m *gameMeter) {
		t.Helper()
		w := NewWave(ctx)
		sk := NewFnSkimmer(func(context.Context, int, error) error { time.Sleep(gameWork); m.out(); return nil }).In(w)
		prod := NewTaskLauncher(func(ctx context.Context) error {
			for i := range n {
				m.in()
				if err := sk.Submit(ctx, i); err != nil {
					return err
				}
			}
			return nil
		})
		require.NoError(t, prod.In(w).Start(ctx))
		require.NoError(t, w.Drain(ctx))
	})
	// A: one skim handler fans out n submits into its own scope.
	runGame(t, "A-handler-fan-out", func(t *testing.T, ctx context.Context, n int, m *gameMeter) {
		t.Helper()
		w := NewWave(ctx)
		task := NewTaskLauncher(func(context.Context) error { time.Sleep(gameWork); m.out(); return nil }).
			WithLimits(NewSemaphore(2))
		sk := NewFnSkimmer(func(ctx context.Context, _ int, _ error) error {
			for range n {
				m.in()
				if err := task.Start(ctx); err != nil {
					return err
				}
			}
			return nil
		}).In(w)
		require.NoError(t, sk.Submit(ctx, 0))
		require.NoError(t, w.Drain(ctx))
	})
	// B: an unlimited op feeds itself: each body submits the next, then
	// lingers (holds its goroutine) as long as the work takes.
	runGame(t, "B-unlimited-self-feeding-stream", func(t *testing.T, ctx context.Context, n int, m *gameMeter) {
		t.Helper()
		w := NewWave(ctx)
		var left atomic.Int64
		left.Store(int64(n))
		var op TaskLauncher
		op = NewTaskLauncher(func(ctx context.Context) error {
			defer m.out()
			if left.Add(-1) > 0 {
				m.in()
				if err := op.Start(ctx); err != nil {
					return err
				}
			}
			time.Sleep(20 * gameWork)
			return nil
		})
		m.in()
		require.NoError(t, op.In(w).Start(ctx))
		require.NoError(t, w.Drain(ctx))
	})
	// C: the same through a limited op: a body that misses the permit parks
	// at its submit, releasing its own permit, and the child runs.
	runGame(t, "C-limited-self-feeding-stream", func(t *testing.T, ctx context.Context, n int, m *gameMeter) {
		t.Helper()
		w := NewWave(ctx)
		var left atomic.Int64
		left.Store(int64(n))
		var op TaskLauncher
		op = NewTaskLauncher(func(ctx context.Context) error {
			defer m.out()
			if left.Add(-1) > 0 {
				m.in()
				if err := op.Start(ctx); err != nil {
					return err
				}
			}
			time.Sleep(20 * gameWork)
			return nil
		}).WithLimits(NewSemaphore(2))
		m.in()
		require.NoError(t, op.In(w).Start(ctx))
		require.NoError(t, w.Drain(ctx))
	})
	// D: a body submits n tasks, each through a launcher with a fresh
	// Regulator, so no domain's count passes one.
	runGame(t, "D-fresh-regulator-per-op", func(t *testing.T, ctx context.Context, n int, m *gameMeter) {
		t.Helper()
		w := NewWave(ctx)
		lim := NewSemaphore(2)
		body := NewTaskLauncher(func(ctx context.Context) error {
			for range n {
				m.in()
				op := NewTaskLauncher(func(context.Context) error { time.Sleep(gameWork); m.out(); return nil },
					RegulatedBy(NewRegulator())).WithLimits(lim)
				if err := op.Start(ctx); err != nil {
					return err
				}
			}
			return nil
		})
		require.NoError(t, body.In(w).Start(ctx))
		require.NoError(t, w.Drain(ctx))
	})
	// B2: B with a long linger: the stream's live bodies are its spawn rate
	// times the linger, so a longer linger grows them.
	runGame(t, "B2-unlimited-stream-long-linger", func(t *testing.T, ctx context.Context, n int, m *gameMeter) {
		t.Helper()
		w := NewWave(ctx)
		var left atomic.Int64
		left.Store(int64(n))
		var op TaskLauncher
		op = NewTaskLauncher(func(ctx context.Context) error {
			defer m.out()
			if left.Add(-1) > 0 {
				m.in()
				if err := op.Start(ctx); err != nil {
					return err
				}
			}
			time.Sleep(2 * time.Second)
			return nil
		})
		m.in()
		require.NoError(t, op.In(w).Start(ctx))
		require.NoError(t, w.Drain(ctx))
	})
	// F: upward values while the outer pump drives: an outer handler drives
	// an inner scope whose bodies submit n values up to an outer skimmer,
	// which only the outer pump (busy driving) can run. Inherent: the inner
	// parties may not wait on the outer skim backlog, or the drive deadlocks.
	// The shape is the user's to avoid (no join needed: submit into the
	// outer scope from a task; a join: consume inside the inner scope).
	runGame(t, "F-upward-values-while-outer-pump-drives", func(t *testing.T, ctx context.Context, n int, m *gameMeter) {
		t.Helper()
		w := NewWave(ctx)
		results := NewFnSkimmer(func(context.Context, int, error) error { m.out(); return nil }).In(w)
		fetch := NewFnSkimmer(func(ctx context.Context, _ int, _ error) error {
			return Run(ctx, func(ctx context.Context) error {
				sub := NewWave(ctx)
				item := NewTaskLauncher(func(ctx context.Context) error {
					m.in()
					return results.Submit(ctx, 1)
				})
				for range n {
					if err := item.In(sub).Start(ctx); err != nil {
						return err
					}
				}
				return sub.Drain(ctx)
			})
		}).In(w)
		require.NoError(t, fetch.Submit(ctx, 0))
		require.NoError(t, w.Drain(ctx))
	})
	// G: a skim handler fans n values into its own scope's skimmer.
	runGame(t, "G-handler-fans-values-into-own-scope", func(t *testing.T, ctx context.Context, n int, m *gameMeter) {
		t.Helper()
		w := NewWave(ctx)
		sink := NewFnSkimmer(func(context.Context, int, error) error { time.Sleep(gameWork); m.out(); return nil }).In(w)
		src := NewFnSkimmer(func(ctx context.Context, _ int, _ error) error {
			for i := range n {
				m.in()
				if err := sink.Submit(ctx, i); err != nil {
					return err
				}
			}
			return nil
		}).In(w)
		require.NoError(t, src.Submit(ctx, 0))
		require.NoError(t, w.Drain(ctx))
	})
	fan := func(body func(), opts func(TaskLauncher) TaskLauncher) func(*testing.T, context.Context, int, *gameMeter) {
		return func(t *testing.T, ctx context.Context, n int, m *gameMeter) {
			t.Helper()
			w := NewWave(ctx)
			op := opts(NewTaskLauncher(func(context.Context) error { body(); m.out(); return nil }))
			prod := NewTaskLauncher(func(ctx context.Context) error {
				for range n {
					m.in()
					if err := op.Start(ctx); err != nil {
						return err
					}
				}
				return nil
			})
			require.NoError(t, prod.In(w).Start(ctx))
			require.NoError(t, w.Drain(ctx))
		}
	}
	plain := func(op TaskLauncher) TaskLauncher { return op }
	spin := func() {
		for end := time.Now().Add(gameWork); time.Now().Before(end); {
		}
	}
	// H: a body fans out n unlimited tasks that sleep: they wait for nothing.
	runGame(t, "H-body-fans-unlimited-sleepers", fan(func() { time.Sleep(100 * gameWork) }, plain))
	// I: the same with bodies that use a processor: they wait for the executor.
	runGame(t, "I-body-fans-unlimited-spinners", fan(spin, plain))
	// J: the same behind a limiter (control for H and I).
	runGame(t, "J-body-fans-limited-tasks", fan(spin, func(op TaskLauncher) TaskLauncher {
		return op.WithLimits(NewSemaphore(2))
	}))
	// K: top-level code starts n unlimited tasks whose bodies each start a
	// limited one: the limiter's backlog must hold the top level (propagation
	// through an unlimited hop).
	runGame(t, "K-unlimited-hop-into-limiter", func(t *testing.T, ctx context.Context, n int, m *gameMeter) {
		t.Helper()
		w := NewWave(ctx)
		slow := NewTaskLauncher(func(context.Context) error { time.Sleep(gameWork); m.out(); return nil }).
			WithLimits(NewSemaphore(2))
		hop := NewTaskLauncher(slow.Start)
		for range n {
			m.in()
			require.NoError(t, hop.In(w).Start(ctx))
		}
		require.NoError(t, w.Drain(ctx))
	})
	// L: K through three unlimited hops.
	runGame(t, "L-three-unlimited-hops-into-limiter", func(t *testing.T, ctx context.Context, n int, m *gameMeter) {
		t.Helper()
		w := NewWave(ctx)
		slow := NewTaskLauncher(func(context.Context) error { time.Sleep(gameWork); m.out(); return nil }).
			WithLimits(NewSemaphore(2))
		hop3 := NewTaskLauncher(slow.Start)
		hop2 := NewTaskLauncher(hop3.Start)
		hop1 := NewTaskLauncher(hop2.Start)
		for range n {
			m.in()
			require.NoError(t, hop1.In(w).Start(ctx))
		}
		require.NoError(t, w.Drain(ctx))
	})
	// M: top-level code starts n unlimited tasks that each submit a value to
	// a slow skimmer: the pump's backlog must hold the top level.
	runGame(t, "M-unlimited-hop-into-slow-skimmer", func(t *testing.T, ctx context.Context, n int, m *gameMeter) {
		t.Helper()
		w := NewWave(ctx)
		sk := NewFnSkimmer(func(context.Context, int, error) error { time.Sleep(gameWork); m.out(); return nil }).In(w)
		hop := NewTaskLauncher(func(ctx context.Context) error { return sk.Submit(ctx, 1) })
		for range n {
			m.in()
			require.NoError(t, hop.In(w).Start(ctx))
		}
		require.NoError(t, w.Drain(ctx))
	})
	// E: a body submits n values to a funnel with a slow accumulate.
	runGame(t, "E-funnel-existing-instances", func(t *testing.T, ctx context.Context, n int, m *gameMeter) {
		t.Helper()
		w := NewWave(ctx)
		f := NewMultiFunnel(NewAccumulatorFactory(func() Accumulator[int] {
			return FuncAccumulator[int]{AccumulateFn: func(context.Context, int, error) (FlushPlan, error) {
				time.Sleep(gameWork)
				m.out()
				return FlushAtClose(), nil
			}}
		})).In(w)
		body := NewTaskLauncher(func(ctx context.Context) error {
			for i := range n {
				m.in()
				if err := f.Submit(ctx, i); err != nil {
					return err
				}
			}
			return nil
		})
		require.NoError(t, body.In(w).Start(ctx))
		require.NoError(t, w.Drain(ctx))
	})
}
