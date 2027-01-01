// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool_test

import (
	"bytes"
	"context"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/petenewcomb/streampool"
	"github.com/stretchr/testify/require"
)

func goroutineID() string {
	b := make([]byte, 64)
	return string(bytes.Fields(b[:runtime.Stack(b, false)])[1])
}

func eventually(t *testing.T, cond func() bool) {
	t.Helper()
	require.Eventually(t, cond, 5*time.Second, 100*time.Microsecond)
}

// ran is what a follow-up saw.
type ran struct {
	goroutine string
	submit    error
}

// followUpThatSubmits returns the option of a follow-up that submits op, and where to read
// what it did.
func followUpThatSubmits(submit func(ctx context.Context) error) (o streampool.FlowOption, did <-chan ran) {
	c := make(chan ran, 1)
	return streampool.FlowFollowUpFn(func(ctx context.Context) error {
		c <- ran{goroutineID(), submit(ctx)}
		return nil
	}), c
}

func nothing(context.Context) error { return nil }

// A follow-up of a scope runs on a worker wherever its flow ends, and what it submits goes to
// the scope's default wave.
//
//nolint:contextcheck // a pin has a context of its own
func TestFollowUp_PlaceAndWave(t *testing.T) {
	type (
		option = streampool.FlowOption
		end    func(t *testing.T, ctx context.Context, w streampool.Wave, o option)
	)
	pinned := func(ctx context.Context, o streampool.FlowOption) (pin context.Context) {
		_ = streampool.WithFlow(ctx, func(ctx context.Context) error {
			pin = streampool.PinFlow(ctx)
			return nil
		}, o)
		return pin
	}
	for name, tc := range map[string]struct {
		end     end
		inPlace bool
	}{
		"WithFlow at the top level": {end: func(t *testing.T, ctx context.Context, _ streampool.Wave, o option) {
			t.Helper()
			require.NoError(t, streampool.WithFlow(ctx, nothing, o))
		}},
		"WithFlow in a task": {inPlace: true, end: func(t *testing.T, ctx context.Context, w streampool.Wave, o option) {
			t.Helper()
			require.NoError(t, streampool.NewTaskLauncher(func(ctx context.Context) error {
				return streampool.WithFlow(ctx, nothing, o)
			}).In(w).Start(ctx))
		}},
		"WithFlow in a handler": {end: func(t *testing.T, ctx context.Context, w streampool.Wave, o option) {
			t.Helper()
			require.NoError(t, streampool.NewFnSkimmer(func(ctx context.Context, _ int, _ error) error {
				return streampool.WithFlow(ctx, nothing, o)
			}).In(w).Submit(ctx, 1))
			require.NoError(t, streampool.TrySkimAll(ctx))
		}},
		"WithFlow in an accumulate": {end: func(t *testing.T, ctx context.Context, w streampool.Wave, o option) {
			t.Helper()
			require.NoError(t, streampool.NewFunnel(factoryOf(func(ctx context.Context, _ int) (streampool.FlushPlan, error) {
				return streampool.Discard(), streampool.WithFlow(ctx, nothing, o)
			}, nothing)).In(w).Submit(ctx, 1))
		}},
		"task that ends last": {end: func(t *testing.T, ctx context.Context, w streampool.Wave, o option) {
			t.Helper()
			gate := make(chan struct{})
			require.NoError(t, streampool.WithFlow(ctx, streampool.NewTaskLauncher(func(context.Context) error {
				<-gate
				return nil
			}).In(w).Start, o))
			close(gate)
		}},
		"pin on the scope's goroutine": {end: func(t *testing.T, ctx context.Context, _ streampool.Wave, o option) {
			t.Helper()
			require.NoError(t, streampool.UnpinFlow(pinned(ctx, o)))
		}},
		"pin on a plain goroutine": {end: func(t *testing.T, ctx context.Context, _ streampool.Wave, o option) {
			t.Helper()
			pin, done := pinned(ctx, o), make(chan error)
			go func() { done <- streampool.UnpinFlow(pin) }()
			require.NoError(t, <-done)
		}},
		"hold": {end: func(t *testing.T, ctx context.Context, _ streampool.Wave, o option) {
			t.Helper()
			var cancel context.CancelCauseFunc
			require.NoError(t, streampool.WithFlow(ctx, func(ctx context.Context) error {
				_, cancel = streampool.HoldFlow(ctx)
				return nil
			}, o))
			cancel(nil)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			var handled atomic.Int32
			own := goroutineID
			require.NoError(t, runInScope(t, func(ctx context.Context) error {
				pump := own()
				// It has a value waiting, so that a pump would have a handler to run.
				w, other := streampool.NewWave(ctx), streampool.NewWave(ctx)
				waiting := streampool.NewFnSkimmer(func(context.Context, int, error) error {
					if g := goroutineID(); g != pump {
						t.Errorf("a handler ran on goroutine %s", g)
					}
					return nil
				}).In(other)
				require.NoError(t, streampool.NewTaskLauncher(func(ctx context.Context) error {
					return waiting.Submit(ctx, 1)
				}).In(other).Start(ctx))
				hold := make(chan struct{})
				sink := streampool.NewTaskLauncher(func(context.Context) error {
					<-hold
					handled.Add(1)
					return nil
				})
				o, c := followUpThatSubmits(sink.Start)
				tc.end(t, ctx, w, o)
				r := <-c
				require.NoError(t, r.submit)
				if !tc.inPlace {
					require.NotEqual(t, pump, r.goroutine)
				}
				w.Close()
				require.NoError(t, w.Drain(ctx)) // does not wait for what the follow-up submitted
				require.Zero(t, handled.Load())
				close(hold)
				return nil
			}))
			require.EqualValues(t, 1, handled.Load())
		})
	}
}

// A follow-up in a task or a flush runs before the WithFlow returns; its error goes to the
// drain there too.
func TestFollowUp_InPlaceOnAWorker(t *testing.T) {
	errEnd := errors.New("end")
	check := func(ctx context.Context) error {
		var at string
		err := streampool.WithFlow(ctx, nothing, streampool.FlowFollowUpFn(func(context.Context) error {
			at = goroutineID()
			return errEnd
		}))
		if err != nil || at != goroutineID() {
			return errors.New("not in place")
		}
		return nil
	}
	err := runInScope(t, func(ctx context.Context) error {
		return streampool.NewTaskLauncher(check).Start(ctx)
	})
	require.ErrorIs(t, err, errEnd)
	require.NotContains(t, err.Error(), "not in place")
	err = runInScope(t, func(ctx context.Context) error {
		f := streampool.NewFunnel(factoryOf(func(context.Context, int) (streampool.FlushPlan, error) {
			return streampool.FlushAtClose(), nil
		}, check))
		return f.Submit(ctx, 1)
	})
	require.ErrorIs(t, err, errEnd)
	require.NotContains(t, err.Error(), "not in place")
}

// The errors of follow-ups go to the scope, not to the call that ended the flow.
//
//nolint:contextcheck // a pin has a context of its own
func TestFollowUp_ErrorsGoToTheScope(t *testing.T) {
	errCall, errPin, errHold := errors.New("call"), errors.New("pin"), errors.New("hold")
	fails := func(err error) streampool.FlowOption {
		return streampool.FlowFollowUpFn(func(context.Context) error { return err })
	}
	err := runInScope(t, func(ctx context.Context) error {
		require.NoError(t, streampool.WithFlow(ctx, nothing, fails(errCall)))
		var pin, held context.Context
		var cancel context.CancelCauseFunc
		require.NoError(t, streampool.WithFlow(ctx, func(ctx context.Context) error {
			pin = streampool.PinFlow(ctx)
			return nil
		}, fails(errPin)))
		require.NoError(t, streampool.UnpinFlow(pin))
		require.NoError(t, streampool.WithFlow(ctx, func(ctx context.Context) error {
			held, cancel = streampool.HoldFlow(ctx)
			return nil
		}, fails(errHold)))
		cancel(nil)
		require.NotErrorIs(t, context.Cause(held), errHold)
		return nil
	})
	for _, e := range []error{errCall, errPin, errHold} {
		require.ErrorIs(t, err, e)
	}
}

// Once the scope of its registration has ended, a follow-up runs where the flow ends, and
// cannot submit.
//
//nolint:contextcheck // a pin has a context of its own
func TestFollowUp_AfterTheScope(t *testing.T) {
	task := streampool.NewTaskLauncher(nothing)
	var pin context.Context
	var ended streampool.Wave
	errEnd := errors.New("end")
	var got []error
	require.NoError(t, runInScope(t, func(outer context.Context) error {
		open := streampool.NewWave(outer)
		require.NoError(t, streampool.Run(outer, func(ctx context.Context) error {
			ended = streampool.NewWave(ctx)
			return streampool.WithFlow(ctx, func(ctx context.Context) error {
				pin = streampool.PinFlow(ctx)
				return nil
			}, streampool.FlowFollowUpFn(func(ctx context.Context) error {
				got = append(got, task.Start(ctx), task.InDefaultWave(ctx).Start(ctx),
					task.In(ended).Start(ctx), task.In(open).Start(ctx),
					streampool.WithFlow(ctx, task.Start, streampool.NewFlowTag().Infuse()))
				return errEnd
			}))
		}))
		require.ErrorIs(t, streampool.UnpinFlow(pin), errEnd)
		return nil
	}))
	require.Len(t, got, 5)
	for _, err := range got {
		require.ErrorIs(t, err, streampool.ErrWaveDone)
	}
}

// A follow-up whose flow has gone to another scope runs there, and cannot submit to the scope
// where it was registered.
//
//nolint:contextcheck // a pin has a context of its own
func TestFollowUp_InAnotherScope(t *testing.T) {
	task := streampool.NewTaskLauncher(nothing)
	require.NoError(t, runInScope(t, func(a context.Context) error {
		w := streampool.NewWave(a)
		var pin context.Context
		got := make(chan error, 3)
		require.NoError(t, streampool.WithFlow(a, func(ctx context.Context) error {
			pin = streampool.PinFlow(ctx)
			return nil
		}, streampool.FlowFollowUpFn(func(ctx context.Context) error {
			got <- task.Start(ctx)
			got <- task.InDefaultWave(ctx).Start(ctx)
			got <- task.In(w).Start(ctx)
			return nil
		})))
		require.NoError(t, streampool.Run(context.Background(), func(b context.Context) error {
			return streampool.WithFlow(b, func(context.Context) error { return streampool.UnpinFlow(pin) },
				streampool.ContinueFlow(pin))
		}))
		for range 3 {
			require.ErrorIs(t, <-got, streampool.ErrWaveDone)
		}
		return nil
	}))
}

// A follow-up that was registered outside any scope runs where the flow ends if that is
// outside too. It cannot submit, but it can open a scope.
//
//nolint:contextcheck // the flows start outside the scope on purpose
func TestFollowUp_OfNoScope(t *testing.T) {
	task := streampool.NewTaskLauncher(nothing)
	const want = "streampool: a submit from a follow-up that was registered outside any scope; " +
		"register it with the scope's context"
	require.NoError(t, runInScope(t, func(ctx context.Context) error {
		w := streampool.NewWave(ctx)
		check := func(ctx context.Context) error {
			for _, op := range []streampool.TaskLauncher{task, task.In(w)} {
				require.PanicsWithValue(t, want, func() { _ = op.Start(ctx) })
			}
			require.Panics(t, func() { task.InDefaultWave(ctx) })
			return streampool.Run(ctx, task.Start)
		}
		at := ""
		require.NoError(t, streampool.WithFlow(context.Background(), nothing,
			streampool.FlowFollowUpFn(func(ctx context.Context) error { at = goroutineID(); return check(ctx) })))
		require.Equal(t, goroutineID(), at)
		// Also if it runs in the scope.
		gate, done := make(chan struct{}), make(chan struct{})
		require.NoError(t, streampool.WithFlow(context.Background(), streampool.NewTaskLauncher(func(context.Context) error {
			<-gate
			return nil
		}).In(w).Start, streampool.FlowFollowUpFn(func(ctx context.Context) error {
			defer close(done)
			return check(ctx)
		})))
		close(gate)
		<-done
		return nil
	}))
}

// A follow-up of a partition belongs to the scope of the instance, also with EndFlows.
func TestFollowUp_OfAPartition(t *testing.T) {
	for _, opts := range [][]streampool.FunnelOption{nil, {streampool.EndFlows()}} {
		var n atomic.Int32
		require.NoError(t, runInScope(t, func(ctx context.Context) error {
			count := streampool.NewTaskLauncher(func(context.Context) error { n.Add(1); return nil })
			w := streampool.NewWave(ctx)
			f := streampool.NewFunnel(factoryOf(func(context.Context, int) (streampool.FlushPlan, error) {
				return streampool.FlushAtClose(), nil
			}, nothing), opts...).In(w).Partition(streampool.FlowFollowUpFn(count.Start))
			require.NoError(t, f.Submit(ctx, 1))
			return w.Drain(ctx)
		}))
		require.EqualValues(t, 1, n.Load())
	}
}

// InDefaultWave names the wave of ops without one at the scope's top level, also in a body of
// another wave.
func TestInDefaultWave(t *testing.T) {
	require.Panics(t, func() { streampool.NewTaskLauncher(nothing).InDefaultWave(context.Background()) })
	var n atomic.Int32
	add := func(context.Context, int, error) error { n.Add(1); return nil }
	require.NoError(t, runInScope(t, func(ctx context.Context) error {
		w := streampool.NewWave(ctx)
		hold := make(chan struct{})
		late := streampool.NewTaskLauncher(func(context.Context) error { <-hold; return nil })
		all := func(ctx context.Context) error {
			f := streampool.NewFunnel(factoryOf(func(context.Context, int) (streampool.FlushPlan, error) {
				n.Add(1)
				return streampool.Discard(), nil
			}, nothing))
			return errors.Join(
				late.InDefaultWave(ctx).Start(ctx),
				streampool.NewFnSkimmer(add).InDefaultWave(ctx).Submit(ctx, 1),
				streampool.NewFnLauncher(add).InDefaultWave(ctx).Submit(ctx, 1),
				f.InDefaultWave(ctx).Submit(ctx, 1),
				streampool.NewFnResequencer(0, func(ctx context.Context, _ streampool.Position, v int, err error) error {
					return add(ctx, v, err)
				}).InDefaultWave(ctx).Submit(ctx, 0, 1),
				streampool.NewFnRangeResequencer(0, func(ctx context.Context, _ streampool.Range, v int, err error) error {
					return add(ctx, v, err)
				}).InDefaultWave(ctx).Submit(ctx, 0, 1, 1),
			)
		}
		require.NoError(t, streampool.NewTaskLauncher(all).In(w).Start(ctx))
		require.NoError(t, w.Drain(ctx)) // not held up by late
		close(hold)
		return nil
	}))
	require.EqualValues(t, 5, n.Load())
}

// Flows end on many goroutines while their scope ends. Each follow-up runs once, and what it
// submits runs once or is refused.
//
//nolint:contextcheck // a pin has a context of its own
func TestFollowUp_WhileTheScopeEnds(t *testing.T) {
	for range 200 {
		const n = 8
		var ends, accepted, refused, tasks atomic.Int32
		task := streampool.NewTaskLauncher(func(context.Context) error { tasks.Add(1); return nil })
		var wg sync.WaitGroup
		require.NoError(t, runInScope(t, func(ctx context.Context) error {
			w := streampool.NewWave(ctx)
			for i := range n {
				require.NoError(t, streampool.WithFlow(ctx, func(ctx context.Context) error {
					pin := streampool.PinFlow(ctx)
					if i%2 == 0 {
						return streampool.NewTaskLauncher(func(context.Context) error {
							return streampool.UnpinFlow(pin)
						}).In(w).Start(ctx)
					}
					wg.Go(func() {
						for range i * 10 {
							runtime.Gosched()
						}
						_ = streampool.UnpinFlow(pin)
					})
					return nil
				}, streampool.FlowFollowUpFn(func(ctx context.Context) error {
					defer ends.Add(1)
					switch err := task.Start(ctx); {
					case err == nil:
						accepted.Add(1)
					case errors.Is(err, streampool.ErrWaveDone):
						refused.Add(1)
					default:
						return err
					}
					return nil
				})))
			}
			return nil
		}))
		require.Equal(t, accepted.Load(), tasks.Load(), "the scope waited for what it accepted")
		wg.Wait()
		eventually(t, func() bool { return ends.Load() == n })
		require.EqualValues(t, n, accepted.Load()+refused.Load())
	}
}

// A submit from a follow-up to a wave that is being drained is either in time or refused.
func TestFollowUp_IntoADrainedWave(t *testing.T) {
	for i := range 2000 {
		var tasks, accepted, refused atomic.Int32
		task := streampool.NewTaskLauncher(func(context.Context) error { tasks.Add(1); return nil })
		require.NoError(t, runInScope(t, func(ctx context.Context) error {
			w := streampool.NewWave(ctx)
			hold := i % 40 * 10
			followUp := streampool.FlowFollowUpFn(func(ctx context.Context) error {
				for range hold {
					runtime.Gosched()
				}
				switch err := task.In(w).Start(ctx); {
				case err == nil:
					accepted.Add(1)
				case errors.Is(err, streampool.ErrWaveDone):
					refused.Add(1)
				default:
					return err
				}
				return nil
			})
			require.NoError(t, streampool.WithFlow(ctx, task.In(w).Start, followUp))
			return w.Drain(ctx)
		}))
		require.EqualValues(t, 1, accepted.Load()+refused.Load())
		require.Equal(t, 1+accepted.Load(), tasks.Load())
	}
}

// A panic that ends the scope does not keep its follow-ups from running.
func TestFollowUp_ScopeEndsInAPanic(t *testing.T) {
	var ends atomic.Int32
	require.Panics(t, func() {
		_ = streampool.Run(context.Background(), func(ctx context.Context) error {
			return streampool.WithFlow(ctx, func(context.Context) error { panic("boom") },
				streampool.FlowFollowUpFn(func(context.Context) error { ends.Add(1); return errors.New("lost") }))
		})
	})
	eventually(t, func() bool { return ends.Load() == 1 })
}

// A slow follow-up of a value does not hold up a resequencer.
func TestFollowUp_DoesNotHoldUpAResequencer(t *testing.T) {
	require.NoError(t, runInScope(t, func(ctx context.Context) error {
		second := make(chan struct{})
		r := streampool.NewFnResequencer(0, func(_ context.Context, _ streampool.Position, v int, _ error) error {
			if v == 1 {
				close(second)
			}
			return nil
		})
		for v := range 2 {
			require.NoError(t, streampool.WithFlow(ctx, func(ctx context.Context) error {
				return r.Submit(ctx, uint64(v), v) //nolint:gosec // small
			}, streampool.FlowFollowUpFn(func(context.Context) error { <-second; return nil })))
		}
		return nil
	}))
}

// A value that was submitted to a scope around the submitter's, and is freed without its
// handler, ends its flow as any other does.
func TestFollowUp_OfAFreedUpwardSubmit(t *testing.T) {
	for range 200 {
		var ends atomic.Int32
		ctx, cancel := context.WithCancel(context.Background())
		_ = streampool.Run(ctx, func(ctx context.Context) error {
			w := streampool.NewWave(ctx)
			sink := streampool.NewFnSkimmer(func(context.Context, int, error) error { return nil }).In(w)
			submitted := make(chan struct{})
			require.NoError(t, streampool.NewTaskLauncher(func(ctx context.Context) error {
				defer close(submitted)
				return streampool.Run(ctx, func(ctx context.Context) error {
					return streampool.WithFlow(ctx, func(ctx context.Context) error { return sink.Submit(ctx, 1) },
						streampool.NewFlowKey[int]().Value(1),
						streampool.FlowFollowUpFn(func(context.Context) error { ends.Add(1); return nil }),
						streampool.NewFlowKey[int]().Value(2))
				})
			}).In(w).Start(ctx))
			<-submitted
			cancel()
			return nil
		})
		cancel()
		eventually(t, func() bool { return ends.Load() == 1 })
	}
}
