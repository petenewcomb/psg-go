// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/petenewcomb/streampool"
	"github.com/stretchr/testify/require"
)

// limitedLoad is a call of Run with one Regulator, whose fn submits tasks at a limiter with one
// permit. Two calls inside wait for it, and the submit of a third finds the launcher's gate closed.
type limitedLoad struct {
	limiter streampool.Limiter
	task    streampool.TaskLauncher
	release func()
	reg     *streampool.Regulator
	inside  atomic.Int32
}

func newLimitedLoad(t *testing.T) *limitedLoad {
	t.Helper()
	l := streampool.NewSemaphore(1)
	return &limitedLoad{
		limiter: l,
		task:    streampool.NewTaskLauncher(nop).WithLimits(l),
		release: holdLimiter(t, l),
		reg:     streampool.NewRegulator(),
	}
}

func (l *limitedLoad) run(ctx context.Context, deadline time.Time) (bool, error) {
	return streampool.TryRun(ctx, deadline, func(ctx context.Context) error {
		l.inside.Add(1)
		defer l.inside.Add(-1)
		for range 3 {
			if err := l.task.Start(ctx); err != nil {
				return err
			}
		}
		return nil
	}, streampool.RegulatedBy(l.reg))
}

const entrySettle = 50 * time.Millisecond

// entryBusy is the limit for a try that must succeed: with busy processors new work waits.
const entryBusy = time.Minute

func nop(context.Context) error { return nil }

// New calls wait outside while a submit waits inside, and all of them run in the end.
func TestRun_WaitsWhileWorkInsideWaits(t *testing.T) {
	for _, nested := range []bool{false, true} {
		t.Run(map[bool]string{false: "outside", true: "nested"}[nested], func(t *testing.T) {
			l := newLimitedLoad(t)
			calls := func(ctx context.Context) {
				var wg sync.WaitGroup
				for i := range 20 {
					wg.Go(func() {
						ran, err := l.run(ctx, streampool.Forever)
						if !ran || err != nil {
							t.Errorf("ran=%v err=%v", ran, err)
						}
					})
					if i < 4 {
						time.Sleep(entrySettle) // its submits wait, or it does
					}
				}
				time.Sleep(entrySettle)
				require.LessOrEqual(t, l.inside.Load(), int32(3))
				ran, err := l.run(ctx, time.Now())
				require.NoError(t, err)
				if ran {
					t.Error("a try with an expired deadline ran while work waits")
				}
				l.release()
				wg.Wait()
			}
			if !nested {
				calls(t.Context())
				return
			}
			require.NoError(t, streampool.Run(t.Context(), streampool.NewTaskLauncher(func(ctx context.Context) error {
				calls(ctx)
				return nil
			}).Start))
		})
	}
}

// A place that has not met the bottleneck does not wait for it.
func TestRun_OtherPlaceGoesIn(t *testing.T) {
	l := newLimitedLoad(t)
	done := make(chan error, 4)
	for range cap(done) {
		go func() { _, err := l.run(t.Context(), streampool.Forever); done <- err }()
		time.Sleep(entrySettle)
	}
	require.Equal(t, int32(3), l.inside.Load())
	ran, err := streampool.TryRun(t.Context(), time.Now().Add(entryBusy), nop)
	require.NoError(t, err)
	require.True(t, ran)
	l.release()
	for range cap(done) {
		require.NoError(t, <-done)
	}
}

// A call that waits ends with its ctx or its deadline, and the calls behind it still go in.
func TestRun_LeavesTheLine(t *testing.T) {
	l := newLimitedLoad(t)
	boom := errors.New("boom")
	ctx, cancel := context.WithCancelCause(t.Context())
	type result struct {
		ran bool
		err error
	}
	call := func(ctx context.Context, d time.Time) chan result {
		c := make(chan result, 1)
		go func() { ran, err := l.run(ctx, d); c <- result{ran, err} }()
		time.Sleep(entrySettle)
		return c
	}
	var first [3]chan result
	for i := range first {
		first[i] = call(t.Context(), streampool.Forever)
	}
	cancelled := call(ctx, streampool.Forever)
	expired := call(t.Context(), time.Now().Add(2*entrySettle))
	last := call(t.Context(), streampool.Forever)
	cancel(boom)
	require.Equal(t, result{false, boom}, <-cancelled)
	require.Equal(t, result{false, nil}, <-expired)
	l.release()
	for _, c := range first {
		require.Equal(t, result{true, nil}, <-c)
	}
	require.Equal(t, result{true, nil}, <-last)
}

// A runner with limits has a permit for as long as its goroutine runs user code.
func TestRunner_WithLimits(t *testing.T) {
	a, b := streampool.NewSemaphore(2), streampool.NewSemaphore(1)
	var inA, inB, maxA, maxB atomic.Int32
	enter := func(n, peak *atomic.Int32) func() {
		v := n.Add(1)
		for p := peak.Load(); v > p && !peak.CompareAndSwap(p, v); p = peak.Load() {
		}
		time.Sleep(100 * time.Microsecond)
		return func() { n.Add(-1) }
	}
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			for range 20 {
				err := streampool.NewTaskRunner(func(ctx context.Context) error {
					enter(&inA, &maxA)()
					// The permit of a covers the same limiter here; the one of b is new.
					return streampool.NewTaskRunner(func(ctx context.Context) error {
						enter(&inA, &maxA)()
						enter(&inB, &maxB)()
						return streampool.NewTaskLauncher(nop).
							WithLimits(a, b).Start(ctx)
					}).WithLimits(b, a).Run(ctx)
				}).WithLimits(a).Run(t.Context())
				if err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	require.LessOrEqual(t, maxA.Load(), int32(2))
	require.LessOrEqual(t, maxB.Load(), int32(1))
	for _, l := range []streampool.Limiter{a, b} { // every permit is back
		ran, err := streampool.NewTaskRunner(nop).WithLimits(l).TryRun(t.Context(), time.Now().Add(entryBusy))
		require.NoError(t, err)
		require.True(t, ran)
	}
}

// A body whose call waited has its permits again when fn starts.
func TestRun_FnHasThePermitsOfTheCaller(t *testing.T) {
	busy := newLimitedLoad(t)
	mine := streampool.NewSemaphore(1)
	var in atomic.Int32
	body := streampool.NewTaskLauncher(func(ctx context.Context) error {
		return streampool.Run(ctx, func(context.Context) error {
			if in.Add(1) > 1 {
				t.Error("two bodies under one permit")
			}
			time.Sleep(time.Millisecond)
			in.Add(-1)
			return nil
		}, streampool.RegulatedBy(busy.reg))
	}).WithLimits(mine)
	require.NoError(t, streampool.Run(t.Context(), func(ctx context.Context) error {
		err := streampool.NewTaskLauncher(func(ctx context.Context) error {
			var wg sync.WaitGroup
			for range 4 {
				wg.Go(func() { _, _ = busy.run(ctx, streampool.Forever) })
			}
			time.Sleep(entrySettle)
			busy.release()
			wg.Wait()
			return nil
		}).Start(ctx)
		time.Sleep(entrySettle / 2)
		for range 20 {
			err = errors.Join(err, body.Start(ctx))
		}
		return err
	}))
}

// Two calls that hold one limiter and want the other do not block each other for good.
func TestRunner_WithLimits_OppositeOrder(t *testing.T) {
	a, b := streampool.NewSemaphore(1), streampool.NewSemaphore(1)
	var wg sync.WaitGroup
	for i := range 8 {
		out, in := a, b
		if i%2 == 1 {
			out, in = b, a
		}
		wg.Go(func() {
			for range 200 {
				err := streampool.NewTaskRunner(func(ctx context.Context) error {
					return streampool.NewTaskRunner(nop).WithLimits(in).Run(ctx)
				}).WithLimits(out).Run(t.Context())
				if err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
}

func TestRunner_WithLimits_Expires(t *testing.T) {
	l := streampool.NewSemaphore(1)
	release := holdLimiter(t, l)
	for _, d := range []time.Time{{}, time.Now().Add(10 * time.Millisecond)} {
		ran, err := streampool.NewTaskRunner(nop).WithLimits(l).TryRun(t.Context(), d)
		require.NoError(t, err)
		require.False(t, ran)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	ran, err := streampool.NewTaskRunner(nop).WithLimits(l).TryRun(ctx, streampool.Forever)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.False(t, ran)
	release()
	require.NoError(t, streampool.NewTaskRunner(nop).WithLimits(l).Run(t.Context()))
}

// A panic in fn gives the permits back.
func TestRunner_WithLimits_Panic(t *testing.T) {
	l := streampool.NewSemaphore(1)
	require.PanicsWithValue(t, "boom", func() {
		_ = streampool.NewTaskRunner(func(context.Context) error { panic("boom") }).WithLimits(l).Run(t.Context())
	})
	ran, err := streampool.NewTaskRunner(nop).WithLimits(l).TryRun(t.Context(), time.Now().Add(entryBusy))
	require.NoError(t, err)
	require.True(t, ran)
}

func TestRunner_SameLimiterTwice(t *testing.T) {
	l := streampool.NewSemaphore(1)
	require.Panics(t, func() { _ = streampool.NewTaskRunner(nop).WithLimits(l, l).Run(t.Context()) })
}

func TestRunner(t *testing.T) {
	boom := errors.New("boom")
	var got []int
	r := streampool.NewFnRunner(func(ctx context.Context, v int, err error) error {
		add := streampool.NewFnSkimmer(func(_ context.Context, v int, err error) error {
			got = append(got, v)
			return err
		})
		submit := func(ctx context.Context) error { return add.Submit(ctx, v) }
		return errors.Join(err, streampool.NewTaskLauncher(submit).Start(ctx))
	}).WithLimits(streampool.NewSemaphore(1))
	require.NoError(t, r.Submit(t.Context(), 1))
	require.ErrorIs(t, r.SubmitResult(t.Context(), 2, boom), boom)
	ran, err := r.TrySubmit(t.Context(), time.Now().Add(entryBusy), 3)
	require.NoError(t, err)
	require.True(t, ran)
	require.NoError(t, r.Run(t.Context()))
	require.Equal(t, []int{1, 2, 3, 0}, got)
	require.NotZero(t, r.PC())
}

// A call of Run that waits allocates nothing, nor does a runner that takes a permit.
func TestRun_WaitAllocs(t *testing.T) {
	skipAllocsUnderRace(t)
	const warmup, runs = 50, 50
	free := streampool.NewSemaphore(1)
	reg := streampool.NewRegulator()
	require.Zero(t, allocsPerOp(t, warmup, runs, func() {
		_ = streampool.Run(t.Context(), nop, streampool.RegulatedBy(reg))
	}), "with an option")
	helper := func(opts ...streampool.RegulationOption) {
		var buf [4]streampool.RegulationOption
		_ = streampool.Run(t.Context(), nop, append(append(buf[:0], opts...), streampool.RegulatedAtCaller(1))...)
	}
	require.Zero(t, allocsPerOp(t, warmup, runs, func() { helper(streampool.RegulatedBy(reg)) }), "forwarded")

	r := streampool.NewFnRunner(func(context.Context, int, error) error { return nil }).WithLimits(free)
	require.Zero(t, allocsPerOp(t, warmup, runs, func() { _ = r.Submit(t.Context(), 1) }), "a runner")

	l := newLimitedLoad(t)
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() { _, _ = l.run(t.Context(), streampool.Forever) })
		time.Sleep(entrySettle)
	}
	limited := streampool.NewTaskRunner(nop).WithLimits(l.limiter)
	for name, try := range map[string]func(deadline time.Time) (bool, error){
		"in the line": func(deadline time.Time) (bool, error) {
			return streampool.TryRun(t.Context(), deadline, nop, streampool.RegulatedBy(l.reg))
		},
		"at the limiter": func(deadline time.Time) (bool, error) { return limited.TryRun(t.Context(), deadline) },
	} {
		var ran bool
		n := allocsPerOp(t, warmup, runs, func() { ran, _ = try(time.Now().Add(50 * time.Microsecond)) })
		require.False(t, ran, name)
		require.Zero(t, n, name)
	}
	l.release()
	wg.Wait()
}

// A call with a context from outside, made by work that the submits inside wait for, does not end
// by itself. TryRun ends it.
func TestTryRun_CallThatWorkInsideWaitsFor(t *testing.T) {
	reg := streampool.NewRegulator()
	l := streampool.NewSemaphore(1)
	nops := streampool.NewTaskLauncher(nop).WithLimits(l)
	var ran bool
	var err error
	holder := streampool.NewTaskLauncher(func(context.Context) error {
		time.Sleep(entrySettle) // until the submits wait
		//nolint:contextcheck // a context from outside is the case under test
		ran, err = streampool.TryRun(t.Context(), time.Now().Add(entrySettle), nop, streampool.RegulatedBy(reg))
		return nil
	}).WithLimits(l)
	require.NoError(t, streampool.Run(t.Context(), func(ctx context.Context) error {
		if err := holder.Start(ctx); err != nil {
			return err
		}
		submit := streampool.NewTaskLauncher(nops.Start)
		for range 4 {
			if err := submit.Start(ctx); err != nil {
				return err
			}
		}
		return nil
	}, streampool.RegulatedBy(reg)))
	require.NoError(t, err)
	require.False(t, ran)
}

// Bodies that open scopes do not pile up: whether they wait inside, for a permit of the scope,
// or at its entry, their launcher learns what they wait for.
func TestRun_BodiesAreHeldBack(t *testing.T) {
	const bodies = 2000
	const most = bodies / 4
	limiter := streampool.NewSemaphore(4)
	sleep := func(context.Context) error { time.Sleep(50 * time.Microsecond); return nil }
	slow := streampool.NewTaskLauncher(sleep).WithLimits(limiter)
	fill := func(ctx context.Context) error {
		return errors.Join(slow.Start(ctx), slow.Start(ctx), slow.Start(ctx), slow.Start(ctx))
	}
	busy := streampool.NewRegulator()
	limited := streampool.NewTaskRunner(sleep).WithLimits(limiter)
	for name, open := range map[string]func(ctx context.Context) error{
		"inside": func(ctx context.Context) error { return streampool.Run(ctx, slow.Start) },
		"deeper": func(ctx context.Context) error {
			return streampool.Run(ctx, func(ctx context.Context) error { return streampool.Run(ctx, slow.Start) })
		},
		"permit": limited.Run,
		"entry": func(ctx context.Context) error {
			return streampool.Run(ctx, slow.Start, streampool.RegulatedBy(busy))
		},
	} {
		t.Run(name, func(t *testing.T) {
			var in, peak atomic.Int64
			body := streampool.NewTaskLauncher(func(ctx context.Context) error {
				v := in.Add(1)
				defer in.Add(-1)
				for p := peak.Load(); v > p && !peak.CompareAndSwap(p, v); p = peak.Load() {
				}
				return open(ctx)
			}, streampool.RegulatedBy(streampool.NewRegulator()))
			other := streampool.NewTaskLauncher(func(ctx context.Context) error {
				for range 50 {
					if err := streampool.Run(ctx, fill, streampool.RegulatedBy(busy)); err != nil {
						return err
					}
				}
				return nil
			}, streampool.RegulatedBy(streampool.NewRegulator()))
			require.NoError(t, streampool.Run(t.Context(), func(ctx context.Context) error {
				if name == "entry" { // others keep busy what the place has learned
					for range 20 {
						if err := other.Start(ctx); err != nil {
							return err
						}
					}
				}
				for range bodies {
					if err := body.Start(ctx); err != nil {
						return err
					}
				}
				return nil
			}))
			require.Less(t, peak.Load(), int64(most))
			t.Logf("at most %d bodies of %d", peak.Load(), bodies)
		})
	}
}
