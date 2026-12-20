// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func closedRegulator() (*Regulator, *backlog) {
	r, g := NewRegulator(), newFakeGrounding()
	r.learn(g)
	return r, g
}

const settle = 50 * time.Millisecond

func TestGate_BodyParksUntilOpen(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	r, g := closedRegulator()
	inPool(t, ctx, func(ctx context.Context) {
		wave := NewWave(ctx)
		var ran atomic.Int32
		target := NewTaskLauncher(func(context.Context) error { ran.Add(1); return nil }, RegulatedBy(r))
		submitted := make(chan struct{})
		body := NewTaskLauncher(func(ctx context.Context) error {
			defer close(submitted)
			return target.Start(ctx)
		})
		require.NoError(t, body.In(wave).Start(ctx))
		select {
		case <-submitted:
			t.Fatal("the body's submit went through a closed gate")
		case <-time.After(settle):
		}
		unsaturate(g)
		<-submitted
		require.NoError(t, wave.Drain(ctx))
		assert.Equal(t, int32(1), ran.Load())
	})
}

func TestGate_TopLevelWaitsUntilOpen(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	r, g := closedRegulator()
	inPool(t, ctx, func(ctx context.Context) {
		wave := NewWave(ctx)
		target := NewTaskLauncher(func(context.Context) error { return nil }, RegulatedBy(r)).In(wave)
		done := make(chan error, 1)
		go func() { done <- target.Start(ctx) }()
		select {
		case err := <-done:
			t.Fatalf("a top-level submit went through a closed gate (err %v)", err)
		case <-time.After(settle):
		}
		unsaturate(g)
		require.NoError(t, <-done)
		require.NoError(t, wave.Drain(ctx))
	})
}

func TestGate_TryReportsCannot(t *testing.T) {
	ctx := context.Background()
	r, g := closedRegulator()
	inPool(t, ctx, func(ctx context.Context) {
		wave := NewWave(ctx)
		target := NewTaskLauncher(func(context.Context) error { return nil }, RegulatedBy(r)).In(wave)
		ok, err := target.TryStart(ctx, time.Time{})
		require.NoError(t, err)
		assert.False(t, ok, "a try does not wait at a closed gate")
		unsaturate(g)
		ok, err = target.TryStart(ctx, time.Time{})
		require.NoError(t, err)
		assert.True(t, ok)
		require.NoError(t, wave.Drain(ctx))
	})
}

func TestGate_PumpHandlerSubmitRests(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	r, g := closedRegulator()
	inPool(t, ctx, func(ctx context.Context) {
		wave := NewWave(ctx)
		var ran atomic.Int32
		target := NewTaskLauncher(func(context.Context) error { ran.Add(1); return nil }, RegulatedBy(r)).In(wave)
		returned := make(chan struct{})
		sk := NewFnSkimmer(func(ctx context.Context, _ int, _ error) error {
			defer close(returned)
			return target.Start(ctx)
		}).In(wave)
		require.NoError(t, sk.Submit(ctx, 1))
		drained := make(chan error, 1)
		go func() { drained <- wave.Drain(ctx) }()
		select {
		case <-returned:
		case <-time.After(5 * time.Second):
			t.Fatal("the handler's submit waited at the gate instead of resting")
		}
		time.Sleep(settle)
		assert.Zero(t, ran.Load(), "the rested item does not run while the gate is closed")
		unsaturate(g)
		require.NoError(t, <-drained)
		assert.Equal(t, int32(1), ran.Load())
	})
}

func TestGate_CancelEndsABodysWait(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	r, g := closedRegulator()
	defer unsaturate(g) // the body taught its domain g: leave it drained
	inPool(t, ctx, func(ctx context.Context) {
		wave := NewWave(ctx)
		target := NewTaskLauncher(func(context.Context) error { return nil }, RegulatedBy(r))
		bodyCtx, bodyCancel := context.WithCancel(ctx)
		got := make(chan error, 1)
		body := NewTaskLauncher(func(ctx context.Context) error {
			got <- target.Start(ctx)
			return nil
		}, RegulatedBy(NewRegulator()))
		require.NoError(t, body.In(wave).Start(bodyCtx))
		time.Sleep(settle)
		bodyCancel()
		assert.ErrorIs(t, <-got, context.Canceled)
		require.NoError(t, wave.Drain(ctx))
	})
}

// TestGate_ChainReleasesEveryWaiter: one wake at the clearing lets every
// waiter through, each passing it on as it leaves.

// TestGate_HeldBodyTeachesItsOwnDomain: a body held at a closed gate teaches
// its own op's Regulator the grounding, so later submits to that op wait at
// their own gate (hop-by-hop).
func TestGate_HeldBodyTeachesItsOwnDomain(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	r, g := closedRegulator()
	inPool(t, ctx, func(ctx context.Context) {
		wave := NewWave(ctx)
		target := NewTaskLauncher(func(context.Context) error { return nil }, RegulatedBy(r))
		bodyReg := NewRegulator()
		body := NewTaskLauncher(target.Start, RegulatedBy(bodyReg)).In(wave)
		require.NoError(t, body.Start(ctx))
		time.Sleep(settle)
		assert.True(t, bodyReg.has(g), "the held body taught its own domain")
		held := make(chan error, 1)
		go func() { held <- body.Start(ctx) }()
		select {
		case err := <-held:
			t.Fatalf("a submit to the body op went through while its grounding is saturated (err %v)", err)
		case <-time.After(settle):
		}
		unsaturate(g)
		require.NoError(t, <-held)
		require.NoError(t, wave.Drain(ctx))
	})
}
func TestGate_ChainReleasesEveryWaiter(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	r, g := closedRegulator()
	inPool(t, ctx, func(ctx context.Context) {
		wave := NewWave(ctx)
		target := NewTaskLauncher(func(context.Context) error { return nil }, RegulatedBy(r))
		const n = 5
		var through atomic.Int32
		for range n {
			// Each body op its own domain: a body held at the gate teaches its
			// own op's Regulator, which would hold this loop's next submit to a
			// shared body op (hop-by-hop backpressure).
			body := NewTaskLauncher(func(ctx context.Context) error {
				err := target.Start(ctx)
				through.Add(1)
				return err
			}, RegulatedBy(NewRegulator()))
			require.NoError(t, body.In(wave).Start(ctx))
		}
		time.Sleep(settle)
		require.Zero(t, through.Load())
		unsaturate(g)
		require.NoError(t, wave.Drain(ctx))
		assert.Equal(t, int32(n), through.Load())
	})
}

// TestGate_HandlerSubPoolSubmitHelps: a submit at the top level of a pool a
// handler opens waits at a closed gate, pumping that pool, instead of
// resting: the pool cannot depend on the handler's own pool. Only a
// handler's submits into its own pool rest (TestGate_PumpHandlerSubmitRests).
func TestGate_HandlerSubPoolSubmitHelps(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	r, g := closedRegulator()
	inPool(t, ctx, func(ctx context.Context) {
		wave := NewWave(ctx)
		var ran atomic.Int32
		var opened atomic.Bool
		target := NewTaskLauncher(func(context.Context) error { ran.Add(1); return nil }, RegulatedBy(r))
		var waitedForOpen bool
		sk := NewFnSkimmer(func(ctx context.Context, _ int, _ error) error {
			return WithPool(ctx, func(ctx context.Context) error {
				sub := NewWave(ctx)
				time.AfterFunc(settle, func() {
					opened.Store(true)
					unsaturate(g)
				})
				err := target.In(sub).Start(ctx)
				waitedForOpen = opened.Load()
				if err != nil {
					return err
				}
				return sub.Drain(ctx)
			})
		}).In(wave)
		require.NoError(t, sk.Submit(ctx, 1))
		require.NoError(t, wave.Drain(ctx))
		assert.True(t, waitedForOpen, "the sub-pool's submit waited at the closed gate")
		assert.Equal(t, int32(1), ran.Load())
	})
}

// TestGate_FunnelHoldsOnlyNewInstances: with the funnel's gate closed, a
// submit that can accumulate into an existing idle instance goes on, and one
// that needs a new instance (a fresh partition, which has none) waits.
func TestGate_FunnelHoldsOnlyNewInstances(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	r, g := closedRegulator()
	unsaturate(g) // while the first instance is made
	inPool(t, ctx, func(ctx context.Context) {
		wave := NewWave(ctx)
		var accumulated atomic.Int32
		f := NewFnFunnel(wave, func() Accumulator[int] {
			return FuncAccumulator[int]{
				AccumulateFn: func(context.Context, int, error) (time.Time, error) {
					accumulated.Add(1)
					return time.Time{}, nil
				},
			}
		}, RegulatedBy(r))
		p := f.Partition()
		step := make(chan int)
		results := make(chan error, 3)
		body := NewTaskLauncher(func(ctx context.Context) error {
			for which := range step {
				target := f
				if which == 2 {
					target = p
				}
				results <- target.Submit(ctx, which)
			}
			return nil
		}, RegulatedBy(NewRegulator())).In(wave)
		require.NoError(t, body.Start(ctx))
		step <- 0
		require.NoError(t, <-results)
		require.Eventually(t, func() bool { return accumulated.Load() == 1 }, 5*time.Second, time.Millisecond)
		// Close the gate: f has an idle instance, p has none. The open gate's
		// scan pruned g (it was unsaturated), so the domain learns it again, as
		// it would from the next body that blocks on it.
		g.count.Store(2)
		r.learn(g)
		step <- 1
		select {
		case err := <-results:
			require.NoError(t, err, "a submit into an existing idle instance goes on")
		case <-time.After(5 * time.Second):
			t.Fatal("a submit into an existing idle instance waited at the gate")
		}
		step <- 2
		select {
		case err := <-results:
			t.Fatalf("a submit that needs a new instance went through a closed gate (err %v)", err)
		case <-time.After(settle):
		}
		unsaturate(g)
		require.NoError(t, <-results)
		close(step)
		require.NoError(t, wave.Drain(ctx))
		assert.Equal(t, int32(3), accumulated.Load())
	})
}

// TestAllocsRestedSubmitSteady measures a skim handler's submit that rests at a closed
// gate until the gate opens.
func TestAllocsRestedSubmitSteady(t *testing.T) {
	if raceEnabledInternal {
		t.Skip("sync.Pool drops objects at random under -race")
	}
	r, g := closedRegulator()
	inPool(t, context.Background(), func(ctx context.Context) {
		w := NewWave(ctx)
		var ran, submitted atomic.Int64
		op := NewTaskLauncher(func(context.Context) error {
			ran.Add(1)
			return nil
		}, RegulatedBy(r)).In(w)
		sink := NewFnSkimmer(func(ctx context.Context, _ int, _ error) error {
			submitted.Add(1)
			return op.Start(ctx)
		}).In(w)
		_, ps := poolTopLevel(ctx, "test")
		cycle := func() {
			// Before the gate closes: the handler's domain learns the bottleneck where
			// its submit rests, so a submit to sink would wait there too.
			if err := sink.Submit(ctx, 1); err != nil {
				t.Fatal(err)
			}
			g.count.Store(2)
			r.learn(g)
			if _, err := TrySkim(ctx); err != nil {
				t.Fatal(err)
			}
			ps.mu.Lock()
			resting := ps.rests.Front() != nil
			ps.mu.Unlock()
			if !resting || ran.Load() == submitted.Load() {
				t.Fatal("the submit did not rest")
			}
			unsaturate(g)
			for ran.Load() != submitted.Load() {
				runtime.Gosched()
			}
		}
		for range 100 {
			cycle()
		}
		least := testing.AllocsPerRun(200, cycle)
		for range 4 {
			least = min(least, testing.AllocsPerRun(200, cycle))
		}
		assert.Zero(t, least, "allocations for each rested submit")
	})
}
