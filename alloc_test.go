// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool_test

import (
	"context"
	"fmt"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/petenewcomb/streampool"
)

// These tests guard the per-op allocation counts of the framework's pooled hot
// paths. They run in the normal suite (unlike benchmarks) so an allocation
// regression — a pooled object that stops being recycled — FAILS rather than
// silently slipping through. Each ceiling is the measured floor itself, with no
// margin: allocsPerOp already takes the cleanest of several samples. Raise a ceiling
// only after confirming the new floor is legitimate; lower it when the floor falls.

// Typed handlers (structs, not closures) keep the user side off the hot path so the
// measurement reflects framework allocations.

type allocAddHandler struct{ sum *int64 }

func (h allocAddHandler) Handle(_ context.Context, v int, err error) error {
	if err != nil {
		return err
	}
	atomic.AddInt64(h.sum, int64(v))
	return nil
}

type allocForwardHandler struct{ sink streampool.Skimmer[int] }

func (h *allocForwardHandler) Handle(ctx context.Context, v int, err error) error {
	if err != nil {
		return err
	}
	return h.sink.Submit(ctx, v)
}

// skipAllocsUnderRace skips an allocation-count test under -race. The race
// detector adds per-allocation bookkeeping, so allocs/op is inflated and
// meaningless under -race; these floors are a no-race measurement. Each test
// calls it before it opens its scope, so the skip does not exit inside one.
func skipAllocsUnderRace(t *testing.T) {
	t.Helper()
	if raceEnabled {
		t.Skip("alloc counts are inflated under -race")
	}
}

// allocsPerOp returns the steady-state allocations per call of fn, as the MINIMUM of
// several AllocsPerRun samples. The minimum is the cleanest run — pools warm, no
// worker spawn/retire churn, no GC inside the window — which is the deterministic
// floor we want to guard. (A single AllocsPerRun is flaky on this concurrent codebase:
// occasional worker spawns and async-work attribution add one-off spikes. Asserting
// the floor catches a true pooling regression — which raises the floor — without
// flaking on that noise.)
func allocsPerOp(t *testing.T, warmup, runs int, fn func()) float64 {
	t.Helper()
	for i := 0; i < warmup; i++ {
		fn()
	}
	const samples = 5
	m := testing.AllocsPerRun(runs, fn)
	for i := 1; i < samples; i++ {
		if a := testing.AllocsPerRun(runs, fn); a < m {
			m = a
		}
	}
	return m
}

// skimOne runs one handler of ctx's scope, waiting for one to become ready.
func skimOne(ctx context.Context) error {
	for {
		ran, err := streampool.TrySkim(ctx)
		if ran || err != nil {
			return err
		}
		runtime.Gosched()
	}
}

// TestAllocsLauncherSkimSteady measures one launcher dispatch + one skim of its
// forwarded result on a single long-lived wave (no per-op wave/op construction).
func TestAllocsLauncherSkimSteady(t *testing.T) {
	skipAllocsUnderRace(t)
	inScope(t, context.Background(), func(ctx context.Context) {
		w := streampool.NewWave(ctx)
		var sum int64
		collector := streampool.NewSkimmer[int](allocAddHandler{&sum})
		fetcher := streampool.NewLauncher[int](&allocForwardHandler{collector}).In(w)

		op := func() {
			if err := fetcher.Submit(ctx, 1); err != nil {
				t.Fatalf("submit: %v", err)
			}
			if err := skimOne(ctx); err != nil {
				t.Fatalf("skim: %v", err)
			}
		}
		a := allocsPerOp(t, 500, 1000, op)
		t.Logf("launcher submit+skim: %.2f allocs/op", a)
		// Pooled waveImpl + warm ctx/exEnv make the steady dispatch allocation-free.
		const ceiling = 0
		if a > ceiling {
			t.Errorf("launcher submit+skim allocs/op = %.2f, want <= %d", a, ceiling)
		}
	})
}

// TestAllocsFunnelSubmitSteady measures one funnel submit (accumulate) on a
// long-lived wave + funnel — exercises the pooled funnelInstance.
func TestAllocsFunnelSubmitSteady(t *testing.T) {
	skipAllocsUnderRace(t)
	inScope(t, context.Background(), func(ctx context.Context) {
		w := streampool.NewWave(ctx)
		var sum int64
		collector := streampool.NewSkimmer[int](allocAddHandler{&sum})
		// Pin concurrency to 1: exactly one live accumulator instance exists, so the
		// per-submit allocation count is deterministic (it depends on how many instances
		// coexist, which is otherwise scheduling-dependent).
		funnel := streampool.NewFunnel[int](streampool.NewAccumulatorFactory(func() streampool.Accumulator[int] {
			var s int
			return streampool.FuncAccumulator[int]{
				AccumulateFn: func(_ context.Context, v int, _ error) (streampool.FlushPlan, error) {
					s += v
					return streampool.FlushAtClose(), nil
				},
				FlushFn: func(fctx context.Context) error { return collector.Submit(fctx, s) },
			}
		})).In(w)

		op := func() {
			if err := funnel.Submit(ctx, 1); err != nil {
				t.Fatalf("submit: %v", err)
			}
			// Skim opportunistically to keep the skim queue from growing.
			_, _ = streampool.TrySkim(ctx)
		}
		a := allocsPerOp(t, 500, 1000, op)
		t.Logf("funnel submit (accumulate): %.2f allocs/op", a)
		// Pooled instance/work + warm ctx.
		const ceiling = 0
		if a > ceiling {
			t.Errorf("funnel submit allocs/op = %.2f, want <= %d", a, ceiling)
		}
	})
}

// An accumulate in a partition with a value and a tag, on an item with a flow of its
// own, allocates nothing, and neither does a new instance. The accumulator and the
// options of the item are made once.
func TestAllocsPartitionSteady(t *testing.T) {
	skipAllocsUnderRace(t)
	scope, part, item := streampool.NewFlowKey[int](), streampool.NewFlowKey[int](), streampool.NewFlowKey[int]()
	partTag := streampool.NewFlowTag()
	for _, plan := range []streampool.FlushPlan{streampool.FlushAtClose(), streampool.Discard()} {
		inFlowScope(t, func(ctx context.Context) {
			var acc streampool.Accumulator[int] = streampool.FuncAccumulator[int]{
				AccumulateFn: func(ctx context.Context, _ int, _ error) (streampool.FlushPlan, error) {
					if v, _ := part.From(ctx); v != 2 {
						t.Error("the partition's value is missing")
					}
					return plan, nil
				},
			}
			f := streampool.NewFunnel(streampool.NewAccumulatorFactory(func() streampool.Accumulator[int] { return acc })).
				Partition(part.Value(2), partTag.Infuse()).In(streampool.NewWave(ctx))
			inItem := func(ctx context.Context) error {
				a := allocsPerOp(t, 500, 1000, func() {
					if err := f.Submit(ctx, 1); err != nil {
						t.Fatalf("submit: %v", err)
					}
				})
				if a > 0 {
					t.Errorf("%v: %.2f allocs per submit to a partition", plan, a)
				}
				return nil
			}
			_ = streampool.WithFlow(ctx, inItem, item.Value(3), streampool.NewFlowTag().Infuse())
		}, scope.Value(1))
	}
}

// semaphores returns n limiters of one permit each.
func semaphores(n int) []streampool.Limiter {
	ls := make([]streampool.Limiter, n)
	for i := range ls {
		ls[i] = streampool.NewSemaphore(1)
	}
	return ls
}

// TestAllocsBlockedSubmitSteady measures a submit that must wait for a permit. A
// submit that finds a permit free costs nothing whatever a wait costs, so the test
// counts the submits that started while the body holding the only permit had not
// finished, and fails if they are not nearly all of them.
func TestAllocsBlockedSubmitSteady(t *testing.T) {
	skipAllocsUnderRace(t)
	for _, limiters := range []int{1, 2, 4} {
		t.Run(fmt.Sprintf("limiters=%d", limiters), func(t *testing.T) { testAllocsBlockedSubmit(t, limiters) })
	}
}

func testAllocsBlockedSubmit(t *testing.T, limiters int) {
	t.Helper()
	inScope(t, context.Background(), func(ctx context.Context) {
		w := streampool.NewWave(ctx)
		var finished atomic.Int64
		launcher := streampool.NewTaskLauncher(func(context.Context) error {
			time.Sleep(50 * time.Microsecond) // still runs when the next submit starts
			finished.Add(1)
			return nil
		}).WithLimits(semaphores(limiters)...).In(w)

		var submits, blocked int64
		op := func() {
			if finished.Load() < submits {
				blocked++
			}
			if err := launcher.Start(ctx); err != nil {
				t.Fatalf("start: %v", err)
			}
			submits++
		}
		a := allocsPerOp(t, 100, 200, op)
		t.Logf("submit that waits for a permit: %.2f allocs/op (%d of %d waited)", a, blocked, submits)
		if blocked < submits*9/10 {
			t.Errorf("only %d of %d submits had to wait: the test does not measure the wait", blocked, submits)
		}
		const ceiling = 0
		if a > ceiling {
			t.Errorf("submit that waits for a permit allocs/op = %.2f, want <= %d", a, ceiling)
		}
	})
}

// TestAllocsDeliveredPermitSteady measures a body's submit that finds the limiter
// full: it rests there, and the permit's wake delivers it to a scheduler worker. The
// test counts the submits that started while the body holding the only permit had not
// finished, and fails if they are not nearly all of them.
func TestAllocsDeliveredPermitSteady(t *testing.T) {
	skipAllocsUnderRace(t)
	for _, limiters := range []int{1, 2, 4} {
		t.Run(fmt.Sprintf("limiters=%d", limiters), func(t *testing.T) { testAllocsDeliveredPermit(t, limiters) })
	}
}

func testAllocsDeliveredPermit(t *testing.T, limiters int) {
	t.Helper()
	inScope(t, context.Background(), func(ctx context.Context) {
		w := streampool.NewWave(ctx)
		var submits, rested, finished atomic.Int64
		limited := streampool.NewTaskLauncher(func(context.Context) error {
			time.Sleep(50 * time.Microsecond) // still runs when the next submit starts
			finished.Add(1)
			return nil
		}).WithLimits(semaphores(limiters)...).In(w)
		outer := streampool.NewTaskLauncher(func(ctx context.Context) error {
			if finished.Load() < submits.Load() {
				rested.Add(1)
			}
			submits.Add(1)
			return limited.Start(ctx)
		}).In(w)

		op := func() {
			started := submits.Load()
			if err := outer.Start(ctx); err != nil {
				t.Fatalf("start: %v", err)
			}
			for submits.Load() == started || finished.Load() < started { // one waits, one runs
				runtime.Gosched()
			}
		}
		a := allocsPerOp(t, 100, 200, op)
		t.Logf("delivered permit: %.2f allocs/op (%d of %d rested)", a, rested.Load(), submits.Load())
		if rested.Load() < submits.Load()*9/10 {
			t.Errorf("only %d of %d submits had to rest: the test does not measure the delivery", rested.Load(), submits.Load())
		}
		const ceiling = 0
		if a > ceiling {
			t.Errorf("delivered permit allocs/op = %.2f, want <= %d", a, ceiling)
		}
	})
}

// TestAllocsFollowUpPerItem measures items that take a follow-up through a funnel, one for
// each or one for ten. The WithFlow call that registers it allocates once, and each round starts
// some workers. A further allocation for each item exceeds the limit.
func TestAllocsFollowUpPerItem(t *testing.T) {
	skipAllocsUnderRace(t)
	const items = 100
	for _, calls := range []int{items, items / 10} {
		inScope(t, context.Background(), func(ctx context.Context) {
			n := 0
			f := streampool.NewFunnel(factoryOf(func(context.Context, int) (streampool.FlushPlan, error) {
				n++
				if n%items == 0 {
					return streampool.Discard(), nil
				}
				return streampool.FlushAtClose(), nil
			}, nothing)).In(streampool.NewWave(ctx))
			var started, ran atomic.Int64
			followUp := streampool.NewFlowTag().FollowUpFn(func(context.Context) error { ran.Add(1); return nil })
			submit := func(ctx context.Context) error {
				for range items / calls {
					if err := f.Submit(ctx, 1); err != nil {
						return err
					}
				}
				return nil
			}
			a := allocsPerOp(t, 100, 100, func() {
				for range calls {
					if err := streampool.WithFlow(ctx, submit, followUp); err != nil {
						t.Fatal(err)
					}
				}
				for started.Add(int64(calls)); ran.Load() < started.Load(); { // else they pile up
					runtime.Gosched()
				}
			})
			t.Logf("%d items in %d calls: %.0f allocs", items, calls, a)
			if a > float64(calls+items/2) {
				t.Errorf("%d items in %d calls: %.0f allocs, want about one for each call", items, calls, a)
			}
		})
	}
}

// TestAllocsWavePerCycle measures one full drain cycle of a freshly constructed
// Wave with a funnel: construct via NewWave, dispatch a few inputs, drain. This is
// the guard that catches a pooling regression in the wave/funnel/instance lifecycle
// (e.g. instance wrappers not recycled at drain). A fresh wave and ops are
// constructed each cycle (the realistic pattern), so the count includes the funnel
// struct + fresh wavestate; the assertion is that it stays CONSTANT across cycles.
func TestAllocsWavePerCycle(t *testing.T) {
	skipAllocsUnderRace(t)
	inScope(t, context.Background(), func(ctx context.Context) {
		var sum int64
		collector := streampool.NewSkimmer[int](allocAddHandler{&sum})

		cycle := func() {
			w := streampool.NewWave(ctx)
			funnel := streampool.NewFunnel[int](streampool.NewAccumulatorFactory(func() streampool.Accumulator[int] {
				var s int
				return streampool.FuncAccumulator[int]{
					AccumulateFn: func(_ context.Context, v int, _ error) (streampool.FlushPlan, error) {
						s += v
						return streampool.FlushAtClose(), nil
					},
					FlushFn: func(fctx context.Context) error { return collector.Submit(fctx, s) },
				}
			})).In(w)
			for k := 0; k < 4; k++ {
				if err := funnel.Submit(ctx, 1); err != nil {
					t.Fatalf("submit: %v", err)
				}
			}
			if err := w.Drain(ctx); err != nil {
				t.Fatalf("drain: %v", err)
			}
		}
		a := allocsPerOp(t, 200, 500, cycle)
		t.Logf("wave per cycle (funnel, 4 inputs): %.2f allocs/cycle", a)
		// One is the funnel's identity, and 5 are this test's own closures and
		// accumulator state.
		const ceiling = 6
		if a > ceiling {
			t.Errorf("wave per cycle allocs = %.2f, want <= %d", a, ceiling)
		}
	})
}

// TestUpwardSubmitAllocs: an upward submit — from an inner scope into a wave
// of its outer scope — allocates nothing of its own (PN 2026-12-06: zero).
func TestUpwardSubmitAllocs(t *testing.T) {
	skipAllocsUnderRace(t)
	sink := streampool.NewFnSkimmer(func(context.Context, int, error) error { return nil })
	inScope(t, context.Background(), func(outer context.Context) {
		s := sink.In(streampool.NewWave(outer))
		inScope(t, outer, func(inner context.Context) {
			got := allocsPerOp(t, 100, 500, func() {
				_ = s.Submit(inner, 1)
				_ = streampool.TrySkimAll(inner)
				_ = streampool.TrySkimAll(outer)
			})
			if got != 0 {
				t.Errorf("an upward submit allocates %v per op, want 0", got)
			}
		})
	})
}
