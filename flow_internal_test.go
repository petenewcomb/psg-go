// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestFlowCoalesceMechanism is the DETERMINISTIC proof of the CP-R6b invariant,
// driving the union-find primitives directly (a funnel instance's co-accumulation
// is a runtime accident — submit runs inline or async — so no black-box submit can
// pin "N flows → one fire"). It merges three independent definitional instances into
// one component, as one funnel instance's union would, then drains them in order and
// asserts the follow-up fires EXACTLY ONCE — at the last drain, not before — and
// that the shared component node is reclaimed.
func TestFlowCoalesceMechanism(t *testing.T) {
	chk := require.New(t)

	var sharedBal atomic.Int64
	sh := func(d int) { sharedBal.Add(int64(d)) }
	flowSharedAllocHook.Store(&sh)
	defer flowSharedAllocHook.Store(nil)

	var fires int
	fn := func(context.Context, any) error { fires++; return nil }
	id := &flowIdentity{kind: flowTagIdent, definitionalFn: fn}
	mk := func() *flowInstance {
		in := flowInstancePool.Get()
		in.fn = fn
		in.definitional = true
		in.id = id
		in.count.Store(1) // one carrier, released by the unref below
		return in
	}
	inA, inB, inC := mk(), mk(), mk()

	// As batchFlow does when all three co-accumulate in one funnel instance.
	id.mergeMu.Lock()
	mergeDefinitional(inA, inB)
	mergeDefinitional(inB, inC)
	id.mergeMu.Unlock()
	chk.EqualValues(1, sharedBal.Load(), "one shared component node for the merged trio")

	carrier := newSealedCtxMeta() // in no scope, as a WithFlow call outside one
	defer unrefMeta(carrier)

	// Drain in order (in place, no scope): only the LAST reaching zero fires.
	chk.NoError(inA.unref(true, nil, carrier))
	chk.Equal(0, fires, "no fire while the component is still live")
	chk.NoError(inB.unref(true, nil, carrier))
	chk.Equal(0, fires, "no fire while the component is still live")
	chk.NoError(inC.unref(true, nil, carrier))
	chk.Equal(1, fires, "the last drain fires the coalesced follow-up exactly once")

	chk.EqualValues(0, sharedBal.Load(), "the component node reclaims when it fires")
}

// TestFlowCoalesceConservation exercises the CP-R6b coalescing union-find along
// its reclaim-critical paths — N flows co-accumulating in one funnel instance
// (their separate definitional instances merging into one component), and that
// merged component draining CONCURRENTLY across a downstream fan-out (the shared
// tree dereffed under mergeMu contention) — and asserts that (a) the definitional
// follow-up fires EXACTLY ONCE per aggregated flow and (b) every sharedNode drawn
// from sharedNodePool comes back once the flow drains. Both scenarios pin
// co-accumulation deterministically (a funnel INSTANCE is one aggregation is one
// flow; whether independent flows land in the SAME instance is a timing accident, so
// a cross-instance fire count is intentionally not asserted). It runs white-box to
// install the shared alloc seam; a leaked component node leaves sharedBal positive, a
// double-free trips the underflow panic in derefShared.
//
//nolint:contextcheck // some ctxs here are rooted at context.Background(), outside the scope, on purpose
func TestFlowCoalesceConservation(t *testing.T) {
	chk := require.New(t)

	var sharedBal atomic.Int64
	sh := func(d int) { sharedBal.Add(int64(d)) }
	flowSharedAllocHook.Store(&sh)
	defer flowSharedAllocHook.Store(nil)

	settled := func(where string) {
		chk.Eventuallyf(func() bool { return sharedBal.Load() == 0 },
			5*time.Second, 2*time.Millisecond,
			"%s: shared leak (%d)", where, sharedBal.Load())
	}

	var fires atomic.Int32
	tag := NewFlowTag(FlowFollowUpFn(func(context.Context) error { fires.Add(1); return nil }))

	// (A) Five flow roots submitted SEQUENTIALLY into one funnel co-accumulate in a
	// single instance (each submit reuses the live instance): their five separate
	// definitional instances coalesce into one component, fire once, all reclaimed.
	fires.Store(0)
	inScope(t, context.Background(), func(ctx context.Context) {
		w1 := NewWave(ctx)
		f1 := NewMultiFunnel(NewAccumulatorFactory(func() Accumulator[int] {
			return NewAccumulator(
				func(context.Context, int, error) (FlushPlan, error) { return FlushAtClose(), nil },
				func(context.Context) error { return nil })
		})).In(w1)
		for i := 0; i < 5; i++ {
			v := i
			chk.NoError(WithFlow(context.Background(), func(ctx context.Context) error {
				return f1.Submit(ctx, v)
			}, tag.Infuse()))
		}
		chk.NoError(w1.Drain(ctx))
	})
	// Fire count is nondeterministic (the five flows co-accumulate into one instance
	// only when submit runs inline — usually, not always); conservation is the
	// invariant. Range-check only: at least one fire, never more than five.
	chk.Eventually(func() bool { n := fires.Load(); return n >= 1 && n <= 5 }, 5*time.Second, 5*time.Millisecond,
		"single-funnel fires between one and five times")
	settled("single funnel")

	// (B) Concurrent downstream drain: four flows co-accumulate in one funnel
	// instance (merged component), whose flush fans the single aggregate out to eight
	// CONCURRENT downstream tasks — all carrying that one component. Their concurrent
	// completion derefs the shared tree under mergeMu contention (the real
	// concurrency surface: sibling count→0 derefs racing). One flow, so exactly one
	// fire; still fully reclaimed.
	fires.Store(0)
	inScope(t, context.Background(), func(ctx context.Context) {
		wUp, wDown := NewWave(ctx), NewWave(ctx)
		release := make(chan struct{})
		task := NewTaskLauncher(func(context.Context) error { <-release; return nil })
		fc := NewMultiFunnel(NewAccumulatorFactory(func() Accumulator[int] {
			return NewAccumulator(
				func(context.Context, int, error) (FlushPlan, error) { return FlushAtClose(), nil },
				func(ctx context.Context) error {
					for k := 0; k < 8; k++ {
						if err := task.In(wDown).Start(ctx); err != nil {
							return err
						}
					}
					return nil
				})
		})).In(wUp)
		for i := 0; i < 4; i++ {
			v := i
			chk.NoError(WithFlow(context.Background(), func(ctx context.Context) error {
				return fc.Submit(ctx, v)
			}, tag.Infuse()))
		}
		chk.NoError(wUp.Drain(ctx)) // flush fans out onto wDown
		close(release)
		chk.NoError(wDown.Drain(ctx))
	})
	// Each fc instance is one component firing once after its eight downstream tasks
	// deref it concurrently; the four flows co-accumulate into one instance (usually)
	// or a few, so fires is in [1,4]. Conservation is the invariant under the
	// concurrent deref contention.
	chk.Eventually(func() bool { n := fires.Load(); return n >= 1 && n <= 4 }, 5*time.Second, 5*time.Millisecond,
		"merged component fires after concurrent downstream drain")
	settled("concurrent downstream drain")
}

// TestFunnelDriver: the flush belongs to the accumulate that set the plan in effect,
// or to the first one (docs/plan/funnel.md, "Whose context"). The instance has a
// reference on that accumulate's meta and flow, and moves it only when the plan
// changes.
//
//nolint:contextcheck // some ctxs here are rooted at context.Background(), outside the scope, on purpose
func TestFunnelDriver(t *testing.T) {
	chk := require.New(t)
	key := NewFlowKey[int]()
	later := time.Now().Add(time.Hour)
	plans := []FlushPlan{{}, FlushAtClose(), FlushAt(later), FlushAt(later), {}, FlushAtClose(), FlushAtClose()}
	drivers := []int{0, 0, 2, 2, 2, 5, 5}

	var metas []*ctxMeta
	origin := -1
	inScope(t, context.Background(), func(ctx context.Context) {
		wave := NewWave(ctx)
		f := NewFunnel(NewAccumulatorFactory(func() Accumulator[int] {
			return NewAccumulator(
				func(ctx context.Context, v int, _ error) (FlushPlan, error) {
					m, _ := metaFromContext(ctx)
					metas = append(metas, m)
					return plans[v], nil
				},
				func(ctx context.Context) error {
					o, ok := OriginFlow(ctx)
					chk.True(ok)
					origin, _ = key.From(o)
					return nil
				},
			)
		})).In(wave)
		for i := range plans {
			chk.NoError(WithFlow(ctx, func(ctx context.Context) error {
				return f.Submit(ctx, i)
			}, key.Value(i)))
			inst := f.queue.cur
			chk.Same(metas[drivers[i]], inst.driver, "after value %d", i)
			chk.Same(inst.driver.riders, inst.driver.reads)
		}
		chk.NoError(wave.Drain(ctx))
	})
	chk.Equal(5, origin, "the flush's origin is the accumulate that set its plan")
}
