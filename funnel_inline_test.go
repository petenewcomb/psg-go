// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool_test

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/petenewcomb/streampool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The rules of docs/plan/funnel.md, one by one.

type (
	accumulateFn func(ctx context.Context, v int) (streampool.FlushPlan, error)
	flushFn      func(ctx context.Context) error
)

func factoryOf(acc accumulateFn, flush flushFn) streampool.AccumulatorFactoryFunc[int] {
	return streampool.NewAccumulatorFactory(func() streampool.Accumulator[int] {
		return streampool.NewAccumulator(
			func(ctx context.Context, v int, _ error) (streampool.FlushPlan, error) { return acc(ctx, v) }, flush)
	})
}

// confirming is an accumulator with a ConfirmFlush.
type confirming struct {
	streampool.FuncAccumulator[int]
	confirm func(ctx context.Context) streampool.FlushPlan
}

func (c confirming) ConfirmFlush(ctx context.Context) streampool.FlushPlan { return c.confirm(ctx) }

type newFunnelFn func(streampool.AccumulatorFactory[int], ...streampool.FunnelOption) streampool.Funnel[int]

func eachFunnelKind(t *testing.T, test func(*testing.T, newFunnelFn)) {
	t.Helper()
	t.Run("one instance", func(t *testing.T) { test(t, streampool.NewFunnel[int]) })
	t.Run("many instances", func(t *testing.T) { test(t, streampool.NewMultiFunnel[int]) })
}

// An accumulate has ended when its submit returns, and a value of the accumulate's own
// funnel follows it in the same submit.
func TestFunnel_AccumulatesInItsSubmit(t *testing.T) {
	eachFunnelKind(t, func(t *testing.T, newFunnel newFunnelFn) {
		t.Helper()
		var got []int
		require.NoError(t, runInScope(t, func(ctx context.Context) error {
			var f streampool.Funnel[int]
			f = newFunnel(factoryOf(func(ctx context.Context, v int) (streampool.FlushPlan, error) {
				for sub := v * 2; v < 4 && sub < v*2+2; sub++ {
					require.NoError(t, f.Submit(ctx, sub))
				}
				got = append(got, v) // after its submits: they did not run inside it
				return streampool.FlushAtClose(), nil
			}, nil))
			require.NoError(t, f.Submit(ctx, 1))
			require.Equal(t, []int{1, 2, 3, 4, 5, 6, 7}, got)
			return nil
		}))
	})
}

// A NewFunnel has one instance and one accumulate at a time also while accumulates
// wait, in funnels that feed each other from many tasks.
func TestFunnel_CycleOfFunnels(t *testing.T) {
	const tasks, hops = 50, 6
	limit := streampool.NewSemaphore(2)
	var instances, values atomic.Int32
	require.NoError(t, runInScope(t, func(ctx context.Context) error {
		var a, b streampool.Funnel[int]
		pause := streampool.NewTaskLauncher(func(context.Context) error {
			time.Sleep(10 * time.Microsecond)
			return nil
		}).WithLimits(limit)
		sink := streampool.NewFnSkimmer(func(context.Context, int, error) error { return nil })
		stage := func(next *streampool.Funnel[int]) streampool.AccumulatorFactory[int] {
			var busy atomic.Bool
			return streampool.NewAccumulatorFactory(func() streampool.Accumulator[int] {
				instances.Add(1)
				return streampool.NewAccumulator(func(ctx context.Context, v int, _ error) (streampool.FlushPlan, error) {
					require.True(t, busy.CompareAndSwap(false, true))
					defer busy.Store(false)
					values.Add(1)
					require.NoError(t, pause.Start(ctx))
					require.NoError(t, sink.Submit(ctx, v))
					if v > 1 {
						require.NoError(t, next.Submit(ctx, v-1))
					}
					return streampool.FlushAtClose(), nil
				}, nil)
			})
		}
		a, b = streampool.NewFunnel(stage(&b)), streampool.NewFunnel(stage(&a))
		launch := streampool.NewFnLauncher(func(ctx context.Context, i int, _ error) error {
			if i%2 == 0 {
				return a.Submit(ctx, hops)
			}
			return b.Submit(ctx, hops)
		}).WithLimits(limit)
		for i := range tasks {
			require.NoError(t, launch.Submit(ctx, i))
		}
		return nil
	}))
	require.EqualValues(t, tasks*hops, values.Load())
	require.EqualValues(t, 2, instances.Load())
}

// The accumulate that has the instance waits for the skim gate, and the pump that would
// open it is in a handler that feeds the funnel.
func TestFunnel_HandlerFeedsAnAccumulateThatWaitsForItsPump(t *testing.T) {
	const n = 40
	var values atomic.Int32
	require.NoError(t, runInScope(t, func(ctx context.Context) error {
		var f streampool.Funnel[int]
		feed := streampool.NewFnSkimmer(func(ctx context.Context, v int, _ error) error {
			if v > 0 {
				return f.Submit(ctx, 0)
			}
			return nil
		})
		f = streampool.NewFunnel(factoryOf(func(ctx context.Context, v int) (streampool.FlushPlan, error) {
			values.Add(1)
			for range 3 * v {
				if err := feed.Submit(ctx, v); err != nil {
					return streampool.FlushPlan{}, err
				}
			}
			return streampool.FlushAtClose(), nil
		}, nil))
		launch := streampool.NewFnLauncher(func(ctx context.Context, v int, _ error) error { return f.Submit(ctx, v) })
		for range n {
			require.NoError(t, launch.Submit(ctx, 1))
		}
		return nil
	}))
	require.EqualValues(t, n+3*n, values.Load())
}

// A submit from a skim handler to an instance in use returns at once, and its value is
// accumulated all the same. A try from a task gives up at its deadline.
func TestFunnel_BusyInstance(t *testing.T) {
	in, out := make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	var got []int
	require.NoError(t, runInScope(t, func(ctx context.Context) error {
		f := streampool.NewFunnel(factoryOf(func(_ context.Context, v int) (streampool.FlushPlan, error) {
			if v == 0 {
				close(in)
				<-out
			}
			mu.Lock()
			defer mu.Unlock()
			got = append(got, v)
			return streampool.FlushAtClose(), nil
		}, nil))
		task := func(fn func(ctx context.Context) error) {
			require.NoError(t, streampool.NewTaskLauncher(fn, streampool.RegulatedBy(streampool.NewRegulator())).Start(ctx))
		}
		task(func(ctx context.Context) error { return f.Submit(ctx, 0) })
		<-in
		tried := make(chan bool, 1)
		task(func(ctx context.Context) error {
			ok, err := f.TrySubmit(ctx, time.Now().Add(5*time.Millisecond), -1)
			tried <- ok
			return err
		})
		require.False(t, <-tried)
		handler := streampool.NewFnSkimmer(func(ctx context.Context, v int, _ error) error { return f.Submit(ctx, v) })
		for v := 1; v <= 3; v++ {
			require.NoError(t, handler.Submit(ctx, v))
		}
		require.NoError(t, streampool.TrySkimAll(ctx))
		mu.Lock()
		require.Empty(t, got)
		mu.Unlock()
		close(out)
		// A later submit comes after what was left in the list.
		require.NoError(t, f.Submit(ctx, 4))
		mu.Lock()
		defer mu.Unlock()
		require.Equal(t, []int{0, 1, 2, 3, 4}, got)
		return nil
	}))
}

// A top-level submit that waits for the instance pumps meanwhile: here the accumulate
// that it waits for needs that.
func TestFunnel_TopLevelPumpsWhileItWaits(t *testing.T) {
	require.NoError(t, runInScope(t, func(ctx context.Context) error {
		in, handled := make(chan struct{}), make(chan struct{})
		signal := streampool.NewFnSkimmer(func(context.Context, int, error) error {
			close(handled)
			return nil
		})
		f := streampool.NewFunnel(factoryOf(func(ctx context.Context, v int) (streampool.FlushPlan, error) {
			if v == 0 {
				close(in)
				time.Sleep(5 * time.Millisecond) // the other submit waits by now
				if err := signal.Submit(ctx, 0); err != nil {
					return streampool.FlushPlan{}, err
				}
				<-handled
			}
			return streampool.FlushAtClose(), nil
		}, nil))
		require.NoError(t, streampool.NewTaskLauncher(func(ctx context.Context) error { return f.Submit(ctx, 0) }).Start(ctx))
		<-in
		return f.Submit(ctx, 1)
	}))
}

// The flushes of a wave run one at a time, not in a submit, and each instance flushes
// once. FlushAt with a passed time flushes soon also if values keep coming.
func TestFunnel_FlushesOneAtATime(t *testing.T) {
	eachFunnelKind(t, func(t *testing.T, newFunnel newFunnelFn) {
		t.Helper()
		const n = 400
		var flushing atomic.Bool
		var made, flushed, sum, early atomic.Int32
		var closed atomic.Bool
		require.NoError(t, runInScope(t, func(ctx context.Context) error {
			f := newFunnel(streampool.NewAccumulatorFactory(func() streampool.Accumulator[int] {
				made.Add(1)
				count := 0
				done := false
				return streampool.NewAccumulator(func(_ context.Context, v int, _ error) (streampool.FlushPlan, error) {
					require.False(t, done, "a value after the flush")
					count++
					return streampool.FlushAt(time.Now()), nil
				}, func(context.Context) error {
					require.True(t, flushing.CompareAndSwap(false, true), "two flushes at once")
					defer flushing.Store(false)
					require.False(t, done, "flushed twice")
					done = true
					time.Sleep(50 * time.Microsecond)
					flushed.Add(1)
					sum.Add(int32(count)) //nolint:gosec // small
					if !closed.Load() {
						early.Add(1)
					}
					return nil
				})
			}))
			launch := streampool.NewFnLauncher(func(ctx context.Context, v int, _ error) error { return f.Submit(ctx, v) }).
				WithLimits(streampool.NewSemaphore(8))
			for i := range n {
				require.NoError(t, launch.Submit(ctx, i))
				time.Sleep(10 * time.Microsecond)
			}
			closed.Store(true)
			return nil
		}))
		require.EqualValues(t, n, sum.Load())
		require.Equal(t, made.Load(), flushed.Load())
		require.Positive(t, early.Load())
	})
}

func TestFunnel_ConfirmFlush(t *testing.T) {
	soon := func() streampool.FlushPlan { return streampool.FlushAt(time.Now().Add(time.Millisecond)) }
	far := func() streampool.FlushPlan { return streampool.FlushAt(time.Now().Add(time.Hour)) }
	stands := func() streampool.FlushPlan { return streampool.FlushPlan{} }
	passed := func() streampool.FlushPlan { return streampool.FlushAt(time.Now()) }
	for name, tc := range map[string]struct {
		answers []func() streampool.FlushPlan
		flushes int
	}{
		"stands":               {[]func() streampool.FlushPlan{stands}, 1},
		"passed, then stands":  {[]func() streampool.FlushPlan{passed, passed, stands}, 1},
		"passed, then discard": {[]func() streampool.FlushPlan{passed, streampool.Discard}, 0},
		"later, then stands":   {[]func() streampool.FlushPlan{soon, soon, stands}, 1},
		"later than the close": {[]func() streampool.FlushPlan{far}, 1},
		"at the close":         {[]func() streampool.FlushPlan{streampool.FlushAtClose}, 1},
		"discard":              {[]func() streampool.FlushPlan{streampool.Discard}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			eachFunnelKind(t, func(t *testing.T, newFunnel newFunnelFn) {
				t.Helper()
				flushes, asked := 0, make(chan int, len(tc.answers))
				require.NoError(t, runInScope(t, func(ctx context.Context) error {
					n := 0
					f := newFunnel(streampool.NewAccumulatorFactory(func() streampool.Accumulator[int] {
						return confirming{
							FuncAccumulator: streampool.FuncAccumulator[int]{
								AccumulateFn: func(context.Context, int, error) (streampool.FlushPlan, error) { return soon(), nil },
								FlushFn:      func(context.Context) error { flushes++; return nil },
							},
							confirm: func(context.Context) streampool.FlushPlan {
								n++
								asked <- n
								return tc.answers[n-1]()
							},
						}
					}))
					require.NoError(t, f.Submit(ctx, 1))
					for range tc.answers {
						<-asked
					}
					return nil
				}))
				require.Equal(t, tc.flushes, flushes)
			})
		})
	}
}

// While the accumulator is asked, a NewFunnel keeps its instance: a submit waits for it.
func TestFunnel_ConfirmFlushHoldsTheInstance(t *testing.T) {
	made, got := 0, []int(nil)
	require.NoError(t, runInScope(t, func(ctx context.Context) error {
		asked, answer := make(chan struct{}), make(chan struct{})
		f := streampool.NewFunnel(streampool.NewAccumulatorFactory(func() streampool.Accumulator[int] {
			made++
			return confirming{
				FuncAccumulator: streampool.FuncAccumulator[int]{
					AccumulateFn: func(_ context.Context, v int, _ error) (streampool.FlushPlan, error) {
						got = append(got, v)
						if v == 1 {
							return streampool.FlushAt(time.Now()), nil
						}
						return streampool.FlushAtClose(), nil
					},
				},
				confirm: func(context.Context) streampool.FlushPlan {
					close(asked)
					<-answer
					got = append(got, 0)
					return streampool.FlushAtClose()
				},
			}
		}))
		require.NoError(t, f.Submit(ctx, 1))
		<-asked
		ok, err := f.TrySubmit(ctx, time.Now(), -1)
		require.NoError(t, err)
		require.False(t, ok)
		time.AfterFunc(2*time.Millisecond, func() { close(answer) })
		return f.Submit(ctx, 2)
	}))
	require.Equal(t, 1, made)
	require.Equal(t, []int{1, 0, 2}, got)
}

// A panic in Accumulate ends the instance without a flush, is reported on the wave, and
// reaches the submitter. The funnel goes on with a new instance and the values left.
func TestFunnel_PanicInAccumulate(t *testing.T) {
	eachFunnelKind(t, func(t *testing.T, newFunnel newFunnelFn) {
		t.Helper()
		var flushed [][]int
		err := runInScope(t, func(ctx context.Context) error {
			var f streampool.Funnel[int]
			f = newFunnel(streampool.NewAccumulatorFactory(func() streampool.Accumulator[int] {
				var got []int
				return streampool.NewAccumulator(func(ctx context.Context, v int, _ error) (streampool.FlushPlan, error) {
					if v == 2 {
						require.NoError(t, f.Submit(ctx, 20))
						panic("boom")
					}
					got = append(got, v)
					return streampool.FlushAtClose(), nil
				}, func(context.Context) error {
					flushed = append(flushed, got)
					return nil
				})
			}))
			require.NoError(t, f.Submit(ctx, 1))
			require.PanicsWithValue(t, "boom", func() { _ = f.Submit(ctx, 2) })
			err := f.Submit(ctx, 3) // it pumps first, and gets the report
			require.ErrorIs(t, err, streampool.ErrTerminated)
			return errors.Join(err, f.Submit(ctx, 3))
		})
		require.ErrorIs(t, err, streampool.ErrTerminated)
		require.ErrorContains(t, err, "Accumulate:")
		slices.SortFunc(flushed, slices.Compare)
		require.Equal(t, [][]int{{20, 3}}, flushed)
	})
}

// A Discard is for the instance, not for the funnel, and a deadline that it had is void.
func TestFunnel_Discard(t *testing.T) {
	eachFunnelKind(t, func(t *testing.T, newFunnel newFunnelFn) {
		t.Helper()
		var made, flushed atomic.Int32
		require.NoError(t, runInScope(t, func(ctx context.Context) error {
			f := newFunnel(streampool.NewAccumulatorFactory(func() streampool.Accumulator[int] {
				made.Add(1)
				return streampool.NewAccumulator(func(_ context.Context, v int, _ error) (streampool.FlushPlan, error) {
					if v%2 == 0 {
						return streampool.FlushAt(time.Now().Add(time.Duration(v%7) * 100 * time.Microsecond)), nil
					}
					return streampool.Discard(), nil
				}, func(context.Context) error { flushed.Add(1); return nil })
			}))
			for i := range 300 {
				require.NoError(t, f.Submit(ctx, i))
				if i%2 == 0 {
					time.Sleep(time.Duration(i%5) * 100 * time.Microsecond)
				}
			}
			return nil
		}))
		require.GreaterOrEqual(t, made.Load(), int32(150))
		require.Less(t, flushed.Load(), made.Load())
	})
}

// A flush runs under the context of the accumulate that set its deadline, also if that
// was cancelled, and its errors reach the drain.
func TestFunnel_FlushContext(t *testing.T) {
	type key struct{}
	errFlush := errors.New("flush")
	var got any
	var ctxErr error
	err := runInScope(t, func(ctx context.Context) error {
		f := streampool.NewFunnel(factoryOf(func(_ context.Context, v int) (streampool.FlushPlan, error) {
			if v == 2 {
				return streampool.FlushAt(time.Now().Add(time.Hour)), nil
			}
			return streampool.FlushPlan{}, nil
		}, func(ctx context.Context) error {
			got, ctxErr = ctx.Value(key{}), ctx.Err()
			return errFlush
		}))
		for v := 1; v <= 3; v++ {
			c, cancel := context.WithCancel(context.WithValue(ctx, key{}, v))
			require.NoError(t, f.Submit(c, v))
			cancel()
		}
		return nil
	})
	require.ErrorIs(t, err, errFlush)
	require.Equal(t, 2, got)
	require.ErrorIs(t, ctxErr, context.Canceled)
}

// A ConfirmFlush that calls runtime.Goexit ends the instance without a Flush. The
// wave's other flushes and the funnel go on.
func TestFunnel_GoexitInConfirmFlush(t *testing.T) {
	eachFunnelKind(t, func(t *testing.T, newFunnel newFunnelFn) {
		t.Helper()
		asked, made := make(chan struct{}), 0
		var flushed atomic.Int32
		var submitted atomic.Bool
		err := runInScope(t, func(ctx context.Context) error {
			f := newFunnel(streampool.NewAccumulatorFactory(func() streampool.Accumulator[int] {
				made++
				return confirming{
					FuncAccumulator: streampool.FuncAccumulator[int]{
						AccumulateFn: func(_ context.Context, v int, _ error) (streampool.FlushPlan, error) {
							if v == 1 {
								return streampool.FlushAt(time.Now()), nil
							}
							return streampool.FlushAtClose(), nil
						},
						FlushFn: func(context.Context) error { flushed.Add(1); return nil },
					},
					confirm: func(context.Context) streampool.FlushPlan {
						if !submitted.Load() {
							// It can run in the submit, whose goroutine is the scope's own.
							return streampool.FlushAt(time.Now().Add(time.Millisecond))
						}
						close(asked)
						runtime.Goexit()
						return streampool.FlushPlan{}
					},
				}
			}))
			require.NoError(t, f.Submit(ctx, 1))
			submitted.Store(true)
			<-asked
			err := f.Submit(ctx, 2)
			for err != nil { // it can get the report first
				require.ErrorIs(t, err, streampool.ErrTerminated)
				err = f.Submit(ctx, 2)
			}
			return nil
		})
		if err != nil {
			require.ErrorIs(t, err, streampool.ErrTerminated)
			require.ErrorContains(t, err, "ConfirmFlush:")
		}
		require.EqualValues(t, 1, flushed.Load())
		require.LessOrEqual(t, made, 2)
	})
}

// A task that starts tasks in a loop is held back while more than one of them waits for
// the funnel's instance: otherwise all of them would be there at once.
func TestFunnel_TasksOfABodyDoNotPileUp(t *testing.T) {
	const n = 5000
	release := make(chan struct{})
	var started, sum atomic.Int64
	require.NoError(t, runInScope(t, func(ctx context.Context) error {
		f := streampool.NewFunnel(streampool.NewAccumulatorFactory(func() streampool.Accumulator[int] {
			return streampool.NewAccumulator(func(_ context.Context, v int, _ error) (streampool.FlushPlan, error) {
				<-release
				sum.Add(int64(v))
				return streampool.FlushAtClose(), nil
			}, func(context.Context) error { return nil })
		}))
		leaf := streampool.NewTaskLauncher(func(ctx context.Context) error {
			started.Add(1)
			return f.Submit(ctx, 1)
		})
		require.NoError(t, streampool.NewTaskLauncher(func(ctx context.Context) error {
			for range n {
				if err := leaf.Start(ctx); err != nil {
					return err
				}
			}
			return nil
		}).Start(ctx))
		for last := int64(-1); last != started.Load() || last == 0; time.Sleep(100 * time.Millisecond) {
			last = started.Load()
		}
		t.Log("started while the instance is busy:", started.Load())
		assert.Less(t, started.Load(), int64(n/10))
		close(release)
		return nil
	}))
	require.EqualValues(t, n, sum.Load())
}

// The accumulate that has the instance goes on while tasks wait for it: neither its own
// submits nor those of a scope that it waits for are held back by them.
func TestFunnel_InstanceDoesNotWaitForItsWaiters(t *testing.T) {
	const n = 5
	var values, arrived atomic.Int64
	require.NoError(t, runInScope(t, func(ctx context.Context) error {
		op := streampool.RegulatedBy(streampool.NewRegulator())
		nop := streampool.NewTaskLauncher(func(context.Context) error { return nil }, op)
		f := streampool.NewFunnel(factoryOf(func(ctx context.Context, _ int) (streampool.FlushPlan, error) {
			if values.Add(1) > 1 {
				return streampool.FlushAtClose(), nil
			}
			for arrived.Load() < n {
				time.Sleep(time.Millisecond)
			}
			time.Sleep(20 * time.Millisecond) // they wait for the instance
			require.NoError(t, nop.Start(ctx))
			return streampool.FlushAtClose(), streampool.Run(ctx, func(ctx context.Context) error {
				require.NoError(t, nop.Start(ctx))
				return streampool.NewTaskLauncher(nop.Start, op).Start(ctx)
			})
		}, func(context.Context) error { return nil }), op)
		for range n { // each launcher has its own Regulator, which knows of no other task
			require.NoError(t, streampool.NewTaskLauncher(func(ctx context.Context) error {
				arrived.Add(1)
				return f.Submit(ctx, 1)
			}, streampool.RegulatedBy(streampool.NewRegulator())).Start(ctx))
		}
		return nil
	}))
	require.EqualValues(t, n, values.Load())
}

// A task of a scope that an accumulate waits for submits as the accumulate would: its
// value goes in a list, also if the instance is the one that runs the accumulate.
func TestFunnel_SubmitFromANestedScope(t *testing.T) {
	eachFunnelKind(t, func(t *testing.T, newFunnel newFunnelFn) {
		t.Helper()
		nop := func(context.Context) error { return nil }
		viaScope := func(ctx context.Context, submit func(ctx context.Context) error) {
			require.NoError(t, streampool.Run(ctx, func(ctx context.Context) error {
				return streampool.NewTaskLauncher(submit).Start(ctx)
			}))
		}
		require.NoError(t, runInScope(t, func(ctx context.Context) error {
			wave := streampool.NewWave(ctx) // a funnel without one is another in each scope
			var got []string                // each value's start and end
			var own streampool.Funnel[int]
			own = newFunnel(factoryOf(func(ctx context.Context, v int) (streampool.FlushPlan, error) {
				got = append(got, "start")
				if v == 1 {
					viaScope(ctx, func(ctx context.Context) error { return own.Submit(ctx, 2) })
				}
				got = append(got, "end")
				return streampool.FlushAtClose(), nil
			}, nop)).In(wave)
			require.NoError(t, own.Submit(ctx, 1))
			require.Equal(t, []string{"start", "end", "start", "end"}, got)
			return wave.Drain(ctx)
		}))
		// The instance of busy waits for the accumulate of other, which submits to busy.
		require.NoError(t, runInScope(t, func(ctx context.Context) error {
			wave := streampool.NewWave(ctx)
			var values atomic.Int64
			var other streampool.Funnel[int]
			busy := newFunnel(factoryOf(func(ctx context.Context, v int) (streampool.FlushPlan, error) {
				values.Add(1)
				if v == 1 {
					require.NoError(t, other.Submit(ctx, 1))
				}
				return streampool.FlushAtClose(), nil
			}, nop)).In(wave)
			other = newFunnel(factoryOf(func(ctx context.Context, _ int) (streampool.FlushPlan, error) {
				viaScope(ctx, func(ctx context.Context) error { return busy.Submit(ctx, 2) })
				return streampool.FlushAtClose(), nil
			}, nop)).In(wave)
			require.NoError(t, busy.Submit(ctx, 1))
			require.EqualValues(t, 2, values.Load())
			return wave.Drain(ctx)
		}))
	})
}

// A task that runs another submit's accumulate can end before a pump takes the skim
// value that the accumulate submitted: that counts as the task's.
func TestFunnel_SkimValueOutlivesTheTaskThatRanIt(t *testing.T) {
	const wait = 20 * time.Millisecond
	require.NoError(t, runInScope(t, func(ctx context.Context) error {
		wave := streampool.NewWave(ctx)
		skimmed := 0
		sink := streampool.NewFnSkimmer(func(context.Context, int, error) error { skimmed++; return nil }).In(wave)
		nop := func(context.Context) error { return nil }
		entered, release := make(chan struct{}), make(chan struct{})
		f := streampool.NewFunnel(factoryOf(func(ctx context.Context, v int) (streampool.FlushPlan, error) {
			switch v {
			case 1:
				close(entered)
				<-release
			case 2:
				return streampool.FlushAtClose(), sink.Submit(ctx, v)
			}
			return streampool.FlushAtClose(), nil
		}, nop)).In(wave)
		other := streampool.NewFunnel(factoryOf(func(ctx context.Context, v int) (streampool.FlushPlan, error) {
			return streampool.FlushAtClose(), f.Submit(ctx, v)
		}, nop)).In(wave)
		start := func(task func(ctx context.Context) error) {
			require.NoError(t, streampool.NewTaskLauncher(task,
				streampool.RegulatedBy(streampool.NewRegulator())).In(wave).Start(ctx))
		}
		start(func(ctx context.Context) error { return f.Submit(ctx, 1) })
		<-entered
		require.NoError(t, other.Submit(ctx, 2)) // goes in f's list
		done := make(chan struct{})
		start(func(ctx context.Context) error {
			defer close(done)
			return f.Submit(ctx, 3) // runs 2 first
		})
		time.Sleep(wait)
		close(release)
		<-done
		time.Sleep(wait) // the task's record is given back
		require.NoError(t, wave.Drain(ctx))
		require.Equal(t, 1, skimmed)
		return nil
	}))
}

// If the instance of a NewFunnel is busy at its deadline, the submit that has it asks the
// accumulator, and no submit waits for the flush of another funnel.
func TestFunnel_ConfirmFlushWhileBusy(t *testing.T) {
	for name, tc := range map[string]struct {
		answer streampool.FlushPlan
		want   []int // the values, 0 for ConfirmFlush, -1 for Flush
		made   int
	}{
		"flush":   {streampool.FlushPlan{}, []int{1, 2, 0, 10, 3, -1, -1}, 2},
		"stay":    {streampool.FlushAtClose(), []int{1, 2, 0, 10, 3, -1}, 1},
		"discard": {streampool.Discard(), []int{1, 2, 0, 10, 3, -1}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			var mu sync.Mutex
			var got []int
			note := func(v int) {
				mu.Lock()
				defer mu.Unlock()
				got = append(got, v)
			}
			made := 0
			require.NoError(t, runInScope(t, func(ctx context.Context) error {
				flushing, release := make(chan struct{}), make(chan struct{})
				other := streampool.NewFunnel(factoryOf(func(context.Context, int) (streampool.FlushPlan, error) {
					return streampool.FlushAt(time.Now().Add(100 * time.Millisecond)), nil
				}, func(context.Context) error { close(flushing); <-release; return nil }))
				var f streampool.Funnel[int]
				f = streampool.NewFunnel(streampool.NewAccumulatorFactory(func() streampool.Accumulator[int] {
					made++
					return confirming{
						FuncAccumulator: streampool.FuncAccumulator[int]{
							AccumulateFn: func(_ context.Context, v int, _ error) (streampool.FlushPlan, error) {
								note(v)
								switch v {
								case 1:
									// Value 2 has to come before.
									return streampool.FlushAt(time.Now().Add(50 * time.Millisecond)), nil
								case 2:
									<-flushing // after the flush task has found f busy
								}
								return streampool.FlushPlan{}, nil
							},
							FlushFn: func(context.Context) error { note(-1); return nil },
						},
						confirm: func(ctx context.Context) streampool.FlushPlan {
							note(0)
							require.NoError(t, f.Submit(ctx, 10)) // goes in the list
							return tc.answer
						},
					}
				}))
				require.NoError(t, other.Submit(ctx, 1))
				require.NoError(t, f.Submit(ctx, 1))
				require.NoError(t, f.Submit(ctx, 2))
				require.NoError(t, f.Submit(ctx, 3))
				close(release)
				return nil
			}))
			require.Equal(t, tc.want, got)
			require.Equal(t, tc.made, made)
		})
	}
}

// A submit ends an instance while the flush task finds that its deadline has come. The
// one that is second recycles it, and only that one.
func TestFunnel_DiscardAtTheDeadline(t *testing.T) {
	for range 20 {
		require.NoError(t, runInScope(t, func(ctx context.Context) error {
			f := streampool.NewMultiFunnel(factoryOf(func(_ context.Context, v int) (streampool.FlushPlan, error) {
				if v%2 == 1 {
					return streampool.Discard(), nil
				}
				return streampool.FlushAt(time.Now().Add(time.Duration(v%7) * time.Microsecond)), nil
			}, nil))
			feed := streampool.NewTaskLauncher(func(ctx context.Context) error {
				for v := range 2_000 {
					if err := f.Submit(ctx, v); err != nil {
						return err
					}
				}
				return nil
			})
			for range 4 {
				require.NoError(t, feed.Start(ctx))
			}
			return nil
		}))
	}
}
