// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/petenewcomb/streampool"
)

// eventLog is what follow-ups and tasks of a test note down.
type eventLog struct {
	mu     sync.Mutex
	events []string
}

func (l *eventLog) add(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, fmt.Sprintf(format, args...))
}

func (l *eventLog) index(t *testing.T, event string) int {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	at := -1
	for i, e := range l.events {
		if e == event {
			require.Equal(t, -1, at, "%s is there twice", event)
			at = i
		}
	}
	require.NotEqual(t, -1, at, "%s in %v", event, l.events)
	return at
}

// atClose is a funnel that gives what it took in to flush when its wave closes.
func atClose(flush func(context.Context) error, opts ...streampool.Option) streampool.Funnel[int] {
	return streampool.NewFunnel(factoryOf(
		func(context.Context, int) (streampool.FlushPlan, error) { return streampool.FlushAtClose(), nil },
		flush), opts...)
}

// The follow-ups of the items of an instance run at the same time.
func TestFunnelFollowUps_Together(t *testing.T) {
	const n = 20
	var in sync.WaitGroup
	in.Add(n)
	err := streampool.WithPool(t.Context(), func(ctx context.Context) error {
		f := atClose(nothing).InDefaultWave(ctx)
		for range n {
			if err := streampool.WithFlow(ctx, func(ctx context.Context) error { return f.Submit(ctx, 1) },
				streampool.FlowFollowUpFn(func(context.Context) error {
					in.Done()
					in.Wait() // for all others
					return nil
				})); err != nil {
				return err
			}
		}
		return nil
	})
	require.NoError(t, err)
}

// An outer follow-up waits for the inner one and for what that starts, and each sees the
// flow of its registration, also after two funnels.
func TestFunnelFollowUps_Nested(t *testing.T) {
	tenant, batch := streampool.NewFlowKey[int](), streampool.NewFlowKey[string]()
	outerTag, otherTag := streampool.NewFlowTag(), streampool.NewFlowTag()
	for _, funnels := range []int{1, 2} {
		for range 50 {
			var log eventLog
			err := streampool.WithPool(t.Context(), func(ctx context.Context) error {
				w := streampool.NewWave(ctx)
				upload := streampool.NewTaskLauncher(func(context.Context) error {
					time.Sleep(50 * time.Microsecond)
					log.add("upload")
					return nil
				})
				f := atClose(upload.Start)
				if funnels == 2 {
					second := f.In(w)
					f = atClose(func(ctx context.Context) error { return second.Submit(ctx, 1) })
				}
				f = f.Partition(batch.Value("b")).In(w)
				for i := range 3 {
					saw := func(ctx context.Context, what string) {
						v, _ := tenant.From(ctx)
						_, b := batch.From(ctx)
						log.add("%s %d: tenant %d, batch %v, other %v", what, i, v, b, otherTag.InFlow(ctx))
					}
					work := streampool.NewTaskLauncher(func(ctx context.Context) error {
						time.Sleep(20 * time.Microsecond)
						log.add("work %d: outer %v", i, outerTag.InFlow(ctx))
						return nil
					})
					opts := []streampool.FlowOption{
						tenant.Value(i),
						outerTag.FollowUpFn(func(ctx context.Context) error { saw(ctx, "outer"); return nil }),
						streampool.FlowFollowUpFn(func(ctx context.Context) error {
							saw(ctx, "inner")
							return work.Start(ctx)
						}),
					}
					if i == 1 {
						opts = append(opts, otherTag.Infuse())
					}
					if err := streampool.WithFlow(ctx, func(ctx context.Context) error {
						return f.Submit(ctx, 1)
					}, opts...); err != nil {
						return err
					}
				}
				return w.Drain(ctx)
			})
			require.NoError(t, err)
			for i := range 3 {
				inner := log.index(t, fmt.Sprintf("inner %d: tenant %d, batch false, other false", i, i))
				work := log.index(t, fmt.Sprintf("work %d: outer true", i))
				outer := log.index(t, fmt.Sprintf("outer %d: tenant %d, batch false, other false", i, i))
				require.Less(t, log.index(t, "upload"), inner)
				require.Less(t, inner, work)
				require.Less(t, work, outer)
			}
		}
	}
}

// What is submitted from an accumulate holds up the items up to then, and no later one.
func TestFunnelFollowUps_LaterItemDoesNotWait(t *testing.T) {
	var done [3]atomic.Bool
	release, thirdDone := make(chan struct{}), make(chan struct{})
	tags := []streampool.FlowTag{streampool.NewFlowTag(), streampool.NewFlowTag(), streampool.NewFlowTag()}
	err := streampool.WithPool(t.Context(), func(ctx context.Context) error {
		w, uploads := streampool.NewWave(ctx), streampool.NewWave(ctx)
		slow := streampool.NewTaskLauncher(func(ctx context.Context) error {
			<-release
			for i, want := range []bool{true, true, false} {
				if tags[i].InFlow(ctx) != want {
					return fmt.Errorf("tag %d: want %v", i, want)
				}
			}
			if done[0].Load() || done[1].Load() {
				return errors.New("a follow-up did not wait")
			}
			return nil
		}).In(uploads)
		n := 0
		f := streampool.NewFunnel(factoryOf(func(ctx context.Context, _ int) (streampool.FlushPlan, error) {
			n++
			if n == 2 {
				return streampool.FlushAtClose(), slow.Start(ctx)
			}
			return streampool.FlushAtClose(), nil
		}, func(ctx context.Context) error {
			for i := range tags {
				if !tags[i].InFlow(ctx) {
					return fmt.Errorf("tag %d is not in the flush", i)
				}
			}
			return nil
		})).In(w)
		for i := range tags {
			if err := streampool.WithFlow(ctx, func(ctx context.Context) error { return f.Submit(ctx, 1) },
				tags[i].FollowUpFn(func(context.Context) error {
					done[i].Store(true)
					if i == 2 {
						close(thirdDone)
					}
					return nil
				})); err != nil {
				return err
			}
		}
		if err := w.Drain(ctx); err != nil {
			return err
		}
		select {
		case <-thirdDone:
		case <-time.After(20 * time.Second):
			t.Error("the third item waited for what was submitted before it")
		}
		close(release)
		return uploads.Drain(ctx)
	})
	require.NoError(t, err)
	require.True(t, done[0].Load() && done[1].Load() && done[2].Load())
}

// A tag's own follow-up runs once for all items of an instance, also if they come in
// groups of other instances, and where a scope takes on the tag again.
func TestFunnelFollowUps_OwnFollowUpOfTag(t *testing.T) {
	for range 200 {
		var runs, uploads atomic.Int64
		tag := streampool.NewFlowTag(streampool.FlowFollowUpFn(func(context.Context) error {
			runs.Add(1)
			if uploads.Load() != 2 {
				return errors.New("too early")
			}
			return nil
		}))
		err := streampool.WithPool(t.Context(), func(ctx context.Context) error {
			w1, w2 := streampool.NewWave(ctx), streampool.NewWave(ctx)
			if err := w2.Pin(); err != nil {
				return err
			}
			upload := streampool.NewTaskLauncher(func(context.Context) error { uploads.Add(1); return nil })
			last := atClose(func(ctx context.Context) error {
				return streampool.WithFlow(ctx, func(ctx context.Context) error {
					return errors.Join(upload.Start(ctx), upload.Start(ctx))
				}, tag.Infuse())
			}).In(w2)
			for range 3 {
				f := atClose(func(ctx context.Context) error { return last.Submit(ctx, 1) }).In(w1)
				for range 3 {
					if err := streampool.WithFlow(ctx, func(ctx context.Context) error {
						return f.Submit(ctx, 1)
					}, tag.Infuse()); err != nil {
						return err
					}
				}
			}
			err := w1.Drain(ctx)
			w2.Unpin()
			return errors.Join(err, w2.Drain(ctx))
		})
		require.NoError(t, err)
		require.EqualValues(t, 1, runs.Load())
	}
}

// Suppress takes a tag out of what an instance submits: the work does not have it, and its
// follow-up does not wait for the work. The other tags stay.
func TestFunnelFollowUps_Suppress(t *testing.T) {
	a, b := streampool.NewFlowTag(), streampool.NewFlowTag()
	for _, funnels := range []int{1, 2} {
		var bDone atomic.Bool
		aDone := make(chan struct{})
		err := streampool.WithPool(t.Context(), func(ctx context.Context) error {
			upload := streampool.NewTaskLauncher(func(ctx context.Context) error {
				if a.InFlow(ctx) || !b.InFlow(ctx) {
					return fmt.Errorf("has a: %v, b: %v", a.InFlow(ctx), b.InFlow(ctx))
				}
				select {
				case <-aDone:
				case <-time.After(20 * time.Second):
					return errors.New("the follow-up of a waits")
				}
				time.Sleep(time.Millisecond)
				if bDone.Load() {
					return errors.New("the follow-up of b did not wait")
				}
				return nil
			})
			f := atClose(func(ctx context.Context) error { return streampool.WithFlow(ctx, upload.Start, a.Suppress()) })
			if funnels == 2 {
				second := f.InDefaultWave(ctx)
				f = atClose(func(ctx context.Context) error { return second.Submit(ctx, 1) })
			}
			f = f.In(streampool.NewWave(ctx))
			for _, o := range []streampool.FlowOption{
				a.FollowUpFn(func(context.Context) error { close(aDone); return nil }),
				b.FollowUpFn(func(context.Context) error { bDone.Store(true); return nil }),
			} {
				if err := streampool.WithFlow(ctx, func(ctx context.Context) error { return f.Submit(ctx, 1) }, o); err != nil {
					return err
				}
			}
			return nil
		})
		require.NoError(t, err)
		require.True(t, bDone.Load())
	}
}

// Each follow-up of an item runs once, however its instance ends.
func TestFunnelFollowUps_EveryEnd(t *testing.T) {
	const n = 100
	errBoom := errors.New("boom")
	for name, plan := range map[string]func(i int) streampool.FlushPlan{
		"at once":  func(int) streampool.FlushPlan { return streampool.Discard() },
		"deadline": func(int) streampool.FlushPlan { return streampool.FlushAt(time.Now().Add(20 * time.Microsecond)) },
		"unwound": func(i int) streampool.FlushPlan {
			if i%3 == 0 {
				panic(errBoom)
			}
			return streampool.FlushAtClose()
		},
	} {
		for _, multi := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/multi=%v", name, multi), func(t *testing.T) {
				var runs [n]atomic.Int64
				_ = streampool.WithPool(t.Context(), func(ctx context.Context) error {
					w := streampool.NewWave(ctx)
					factory := factoryOf(func(_ context.Context, i int) (streampool.FlushPlan, error) {
						return plan(i), nil
					}, nothing)
					f := streampool.NewFunnel(factory)
					if multi {
						f = streampool.NewMultiFunnel(factory)
					}
					f = f.In(w)
					for i := range n {
						func() {
							defer func() { _ = recover() }()
							_ = streampool.WithFlow(ctx, func(ctx context.Context) error { return f.Submit(ctx, i) },
								streampool.FlowFollowUpFn(func(context.Context) error { runs[i].Add(1); return nil }))
						}()
					}
					return w.Drain(ctx)
				})
				for i := range runs {
					require.EqualValues(t, 1, runs[i].Load(), "item %d", i)
				}
			})
		}
	}
}

// A context from HoldFlow in a flush keeps the follow-ups of all items open, and shows
// their tags also after its cancel.
func TestFunnelFollowUps_Hold(t *testing.T) {
	tag := streampool.NewFlowTag()
	var runs atomic.Int64
	var held context.Context
	var cancel context.CancelCauseFunc
	err := streampool.WithPool(t.Context(), func(ctx context.Context) error {
		w := streampool.NewWave(ctx)
		f := atClose(func(ctx context.Context) error {
			held, cancel = streampool.HoldFlow(ctx)
			return nil
		}).In(w)
		for range 3 {
			if err := streampool.WithFlow(ctx, func(ctx context.Context) error { return f.Submit(ctx, 1) },
				tag.FollowUpFn(func(context.Context) error { runs.Add(1); return nil })); err != nil {
				return err
			}
		}
		err := w.Drain(ctx)
		if runs.Load() != 0 {
			err = errors.Join(err, errors.New("a follow-up did not wait for the hold"))
		}
		cancel(nil)
		return err
	})
	require.NoError(t, err)
	require.EqualValues(t, 3, runs.Load())
	require.True(t, tag.InFlow(held))
}
