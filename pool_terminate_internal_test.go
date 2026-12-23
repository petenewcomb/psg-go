// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"fmt"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func scopeOf(ctx context.Context) *poolScope {
	m, _ := metaFromContext(ctx)
	return m.wave.scope
}

// runTerminated runs fn in a pool on a goroutine of its own, which fn ends by a
// panic or a Goexit, and returns the pool's scope.
func runTerminated(t *testing.T, base context.Context, fn func(context.Context) error) *poolScope {
	t.Helper()
	var ps *poolScope
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		defer func() { _ = recover() }()
		_ = WithPool(base, func(ctx context.Context) error {
			ps = scopeOf(ctx)
			return fn(ctx)
		})
	}()
	select {
	case <-ended:
	case <-time.After(10 * time.Second):
		require.FailNow(t, "WithPool waits")
	}
	return ps
}

// requireRecycled requires that nothing keeps ps, which was terminated. A body of
// reg's domain that blocked at the pool's skim backlog taught it to reg, which
// keeps the pool until reg's next submit prunes it.
func requireRecycled(t *testing.T, ps *poolScope, reg *Regulator) {
	t.Helper()
	require.Eventually(t, func() bool {
		reg.prune()
		return !ps.terminated.Load()
	}, 10*time.Second, 50*time.Microsecond)
}

// Work in each state at the end of the pool: a running body learns of it and its
// submits are refused, waits end, and nothing that had not started runs.
//
//nolint:contextcheck // the other pools are not under this one
func TestTerminate(t *testing.T) {
	user, cancel := context.WithCancel(context.Background())
	defer cancel()
	for _, base := range []context.Context{context.Background(), user} {
		for how, end := range map[string]func(){"panic": func() { panic("boom") }, "Goexit": runtime.Goexit} {
			for _, inHandler := range []bool{false, true} {
				t.Run(fmt.Sprintf("%v/%s/handler=%v", base, how, inHandler), func(t *testing.T) {
					busy, own := NewSemaphore(1), NewSemaphore(1)
					held, release, holder := make(chan struct{}), make(chan struct{}), make(chan error, 1)
					go func() {
						holder <- WithPool(context.Background(), NewTaskLauncher(func(context.Context) error {
							close(held)
							<-release
							return nil
						}).WithLimits(busy).Start)
					}()
					<-held

					reg := NewRegulator()
					ran := make(chan string, 10)
					cause, late, waited, helper := make(chan error, 1), make(chan error, 2), make(chan error, 1), make(chan error, 1)
					ps := runTerminated(t, base, func(ctx context.Context) error {
						values := NewFnSkimmer(func(context.Context, int, error) error {
							ran <- "handler"
							return nil
						})
						bad := NewFnSkimmer(func(context.Context, int, error) error {
							end()
							return nil
						}).WithLimits(own)
						waits := NewTaskLauncher(func(context.Context) error {
							ran <- "task"
							return nil
						}).WithLimits(busy)
						ready := make(chan struct{}, 2)
						for _, body := range []TaskFunc{
							func(ctx context.Context) error {
								ready <- struct{}{}
								<-ctx.Done()
								cause <- context.Cause(ctx)
								for !scopeOf(ctx).terminated.Load() { // set just after the cancellation
									runtime.Gosched()
								}
								late <- values.Submit(ctx, 1)
								late <- waits.Start(ctx)
								return nil
							},
							func(ctx context.Context) error {
								_ = waits.Start(ctx) // rests at the limiter, so the next one waits
								ready <- struct{}{}
								waited <- waits.Start(ctx)
								return nil
							},
						} {
							require.NoError(t, NewTaskLauncher(body, RegulatedBy(reg)).Start(ctx))
						}
						<-ready
						<-ready
						if !inHandler {
							go func() { helper <- waits.Start(ctx) }()
							time.Sleep(2 * time.Millisecond)
							end()
						}
						helper <- errPoolTerminated
						_ = bad.Submit(ctx, 1)
						return Drain(ctx)
					})
					for what, ch := range map[string]chan error{"cause": cause, "waited": waited, "helper": helper, "late": late} {
						for range cap(ch) {
							select {
							case err := <-ch:
								require.ErrorIs(t, err, errPoolTerminated, what)
							case <-time.After(10 * time.Second):
								require.FailNow(t, "still waits: "+what)
							}
						}
					}
					requireRecycled(t, ps, reg)
					close(release)
					require.NoError(t, <-holder)
					require.Empty(t, ran)
					// The handler's permit is back.
					nop := NewTaskLauncher(func(context.Context) error { return nil })
					require.NoError(t, WithPool(context.Background(), nop.WithLimits(own).Start))
				})
			}
		}
	}
}

// Bodies submit while their pool is terminated: no value is left in its queue.
func TestTerminate_WhileBodiesSubmit(t *testing.T) {
	n := 1000
	if testing.Short() {
		n = 100
	}
	reg := NewRegulator()
	for i := range n {
		ps := runTerminated(t, context.Background(), func(ctx context.Context) error {
			values := NewFnSkimmer(func(context.Context, int, error) error { return nil })
			for range 4 {
				_ = NewTaskLauncher(func(ctx context.Context) error {
					for range 3 {
						_ = values.Submit(ctx, 1)
					}
					return nil
				}, RegulatedBy(reg)).Start(ctx)
			}
			for range i % 50 {
				runtime.Gosched()
			}
			panic("boom")
		})
		requireRecycled(t, ps, reg)
	}
}

// An inner pool is terminated while a body that it submitted to the outer pool
// waits there: that body belongs to the outer pool and goes on.
func TestTerminate_AnInnerPool(t *testing.T) {
	l := NewSemaphore(1)
	held, release, holder := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		holder <- WithPool(context.Background(), NewTaskLauncher(func(context.Context) error {
			close(held)
			<-release
			return nil
		}).WithLimits(l).Start)
	}()
	<-held
	ran := make(chan struct{}, 2)
	require.NoError(t, WithPool(context.Background(), func(ctx context.Context) error {
		waits := NewTaskLauncher(func(context.Context) error {
			ran <- struct{}{}
			return nil
		}).WithLimits(l)
		waiting, got := make(chan struct{}), make(chan error, 1)
		up := NewTaskLauncher(func(ctx context.Context) error {
			err := waits.Start(ctx) // rests at the limiter, so the next one waits
			close(waiting)
			if err == nil {
				err = waits.Start(ctx)
			}
			got <- err
			return ctx.Err()
		}).In(NewWave(ctx))
		finished := make(chan struct{})
		defer func() { <-finished }() // the end of fn closes the wave
		return NewTaskLauncher(func(ctx context.Context) error {
			defer close(finished)
			require.PanicsWithValue(t, "boom", func() {
				_ = WithPool(ctx, func(ctx context.Context) error {
					require.NoError(t, NewTaskLauncher(up.Start).Start(ctx))
					<-waiting
					time.Sleep(2 * time.Millisecond)
					panic("boom")
				})
			})
			require.NoError(t, ctx.Err())
			select {
			case err := <-got:
				require.Fail(t, "the wait ended", "%v", err)
			case <-time.After(5 * time.Millisecond):
			}
			close(release)
			return <-got
		}).Start(ctx)
	}))
	require.NoError(t, <-holder)
	require.Len(t, ran, 2)
}

// As at a cancellation, the follow-ups of what a terminated pool frees run, and a
// funnel flushes the values that it holds.
func TestTerminate_FlowsAndFunnels(t *testing.T) {
	followedUp, flushed := make(chan struct{}, 1), make(chan error, 1)
	reg := NewRegulator()
	ps := runTerminated(t, context.Background(), func(ctx context.Context) error {
		values := NewFnSkimmer(func(context.Context, int, error) error { return nil })
		f := NewFnFunnel(NewWave(ctx), func() Accumulator[int] {
			return NewAccumulator(
				func(context.Context, int, error) (time.Time, error) { return time.Time{}, nil },
				func(ctx context.Context) error {
					flushed <- context.Cause(ctx)
					return nil
				})
		}, RegulatedBy(reg))
		require.NoError(t, WithFlow(ctx, func(ctx context.Context) error {
			return values.Submit(ctx, 1)
		}, FlowFollowUpFn(func(context.Context) error {
			followedUp <- struct{}{}
			return nil
		})))
		require.NoError(t, f.Submit(ctx, 1))
		time.Sleep(5 * time.Millisecond) // the instance has the value
		panic("boom")
	})
	requireRecycled(t, ps, reg)
	select {
	case <-followedUp:
	case <-time.After(10 * time.Second):
		require.Fail(t, "no follow-up")
	}
	select {
	case err := <-flushed:
		require.NoError(t, err, "a flush runs under a live ctx")
	case <-time.After(10 * time.Second):
		require.Fail(t, "no flush")
	}
}

// A flush in a nested pool submits a body to this pool, which waits here and then
// submits work further out. Nothing but that body's meta still holds this pool's
// meta when the pool ends.
func TestUpwardBody_OutlivesItsPool(t *testing.T) {
	l := NewSemaphore(1)
	held, release, holder := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		holder <- WithPool(context.Background(), NewTaskLauncher(func(context.Context) error {
			close(held)
			<-release
			return nil
		}).WithLimits(l).Start)
	}()
	<-held
	require.NoError(t, WithPool(context.Background(), func(outer context.Context) error {
		ended := make(chan struct{})
		defer close(ended)
		further := NewTaskLauncher(func(context.Context) error {
			<-ended
			return nil
		}).In(NewWave(outer))
		waits := NewTaskLauncher(func(context.Context) error { return nil }).WithLimits(l)
		return WithPool(outer, func(ctx context.Context) error {
			body := NewTaskLauncher(func(ctx context.Context) error {
				time.AfterFunc(2*time.Millisecond, func() { close(release) })
				for range 2 { // the first rests at the limiter, the second waits
					if err := waits.Start(ctx); err != nil {
						return err
					}
				}
				return further.Start(ctx)
			}).In(NewWave(ctx))
			return WithPool(ctx, func(ctx context.Context) error {
				f := NewFnFunnel(NewWave(ctx), func() Accumulator[int] {
					return NewAccumulator(
						func(context.Context, int, error) (time.Time, error) { return time.Time{}, nil },
						body.Start)
				})
				return f.Submit(ctx, 1)
			})
		})
	}))
	require.NoError(t, <-holder)
}
