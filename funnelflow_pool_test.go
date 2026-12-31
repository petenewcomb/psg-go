// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/petenewcomb/streampool"
	"github.com/stretchr/testify/require"
)

// All work in a pool that is opened in an accumulate sees the values of the item, and
// has the tags of all items. What goes from there to a pool around it leaves the values
// that arrived with the item, and takes along what was added on the way or pinned.
func TestFunnelFlow_PoolInAccumulate(t *testing.T) {
	eachFunnelKind(t, func(t *testing.T, newFunnel newFunnelFn) {
		t.Helper()
		outer, item, part, added := streampool.NewFlowKey[int](), streampool.NewFlowKey[int](),
			streampool.NewFlowKey[int](), streampool.NewFlowKey[int]()
		tags := []streampool.FlowTag{streampool.NewFlowTag(), streampool.NewFlowTag()}
		type saw struct {
			outer, item, part, added int
			tag0, tag1               bool
		}
		look := func(ctx context.Context) (s saw) {
			s.outer, _ = outer.From(ctx)
			s.item, _ = item.From(ctx)
			s.part, _ = part.From(ctx)
			s.added, _ = added.From(ctx)
			s.tag0, s.tag1 = tags[0].InFlow(ctx), tags[1].InFlow(ctx)
			return s
		}
		inside := saw{outer: 1, item: 8, part: 5, tag0: true, tag1: true}
		outside := saw{outer: 1, part: 5, tag0: true, tag1: true}
		plus := func(s saw, n int) saw { s.added = n; return s }
		var got atomic.Int32
		around := []streampool.FlowOption{outer.Value(1), part.Value(0)}
		require.NoError(t, runFlowPool(t, around, func(ctx context.Context) error {
			w := streampool.NewWave(ctx)
			expect := func(ctx context.Context, want saw, _ error) error {
				require.Equal(t, want, look(ctx))
				got.Add(1)
				return nil
			}
			up := streampool.NewFnLauncher(expect).In(w)
			upFunnel := streampool.NewFunnel(streampool.NewAccumulatorFactory(func() streampool.Accumulator[saw] {
				return streampool.NewAccumulator(func(ctx context.Context, want saw, _ error) (streampool.FlushPlan, error) {
					return streampool.FlushAtClose(), expect(ctx, want, nil)
				}, func(context.Context) error { return nil })
			})).In(w)
			work := func(ctx context.Context, mid streampool.Launcher[saw]) {
				require.NoError(t, expect(ctx, inside, nil))
				require.NoError(t, up.Submit(ctx, outside))
				require.NoError(t, upFunnel.Submit(ctx, outside))
				require.NoError(t, mid.Submit(ctx, inside))
				require.NoError(t, streampool.WithFlow(ctx, func(ctx context.Context) error {
					require.NoError(t, mid.Submit(ctx, plus(inside, 2)))
					return up.Submit(ctx, plus(outside, 2))
				}, added.Value(2)))
				require.NoError(t, streampool.WithFlow(ctx, func(ctx context.Context) error {
					return up.Submit(ctx, inside)
				}, item.Value(8)))
				pin := streampool.PinFlow(ctx)
				require.NoError(t, streampool.WithFlow(ctx, func(ctx context.Context) error {
					return up.Submit(ctx, inside)
				}, streampool.ContinueFlow(pin))) //nolint:contextcheck // a pin has a context of its own
				require.NoError(t, streampool.UnpinFlow(pin)) //nolint:contextcheck // as above
			}
			f := newFunnel(factoryOf(func(ctx context.Context, v int) (streampool.FlushPlan, error) {
				if v == 0 {
					return streampool.FlushAtClose(), nil
				}
				return streampool.FlushAtClose(), streampool.WithPool(ctx, func(ctx context.Context) error {
					iw := streampool.NewWave(ctx)
					mid := streampool.NewFnLauncher(expect).In(iw)
					work(ctx, mid)
					require.NoError(t, streampool.NewTaskLauncher(func(ctx context.Context) error {
						work(ctx, mid)
						return streampool.WithPool(ctx, func(ctx context.Context) error {
							work(ctx, mid)
							return nil
						})
					}).In(iw).Start(ctx))
					sum := streampool.NewFunnel(factoryOf(func(context.Context, int) (streampool.FlushPlan, error) {
						return streampool.FlushAtClose(), nil
					}, func(ctx context.Context) error {
						work(ctx, mid)
						return nil
					})).In(iw)
					return sum.Submit(ctx, 0)
				})
			}, func(context.Context) error { return nil })).Partition(part.Value(5)).In(w)
			for v := range 2 {
				require.NoError(t, streampool.WithFlow(ctx, func(ctx context.Context) error {
					return f.Submit(ctx, v)
				}, item.Value(7+v), part.Value(6), tags[v].Infuse()))
			}
			return nil
		}))
		require.EqualValues(t, 4*8, got.Load())
	})
}

// In a funnel with EndFlows an instance has nothing of its items and its pool, and the
// follow-ups of an item run when its accumulate ends, or when its pin goes.
func TestFunnelFlow_EndFlows(t *testing.T) {
	for _, newFunnel := range []newFunnelFn{streampool.NewFunnel[int], streampool.NewMultiFunnel[int]} {
		pool, item, part := streampool.NewFlowKey[int](), streampool.NewFlowKey[int](), streampool.NewFlowKey[int]()
		tag := streampool.NewFlowTag()
		var ends atomic.Int32
		look := func(ctx context.Context) [4]int {
			p, _ := pool.From(ctx)
			i, _ := item.From(ctx)
			q, _ := part.From(ctx)
			if tag.InFlow(ctx) {
				return [4]int{p, i, q, 1}
			}
			return [4]int{p, i, q, 0}
		}
		//nolint:contextcheck // a pin has a context of its own
		require.NoError(t, runFlowPool(t, []streampool.FlowOption{pool.Value(1)}, func(ctx context.Context) error {
			var pin context.Context
			bare := streampool.NewTaskLauncher(func(ctx context.Context) error {
				require.Equal(t, [4]int{0, 0, 5, 0}, look(ctx))
				return nil
			})
			f := newFunnel(factoryOf(func(ctx context.Context, v int) (streampool.FlushPlan, error) {
				require.Equal(t, [4]int{1, v, 5, 1}, look(ctx))
				if v == 2 {
					pin = streampool.PinFlow(ctx)
				}
				return streampool.FlushAtClose(), bare.Start(ctx)
			}, func(ctx context.Context) error {
				require.Equal(t, [4]int{0, 0, 5, 0}, look(ctx))
				require.EqualValues(t, 2, ends.Load())
				//nolint:contextcheck // a pin has a context of its own
				require.NoError(t, streampool.WithFlow(ctx, func(ctx context.Context) error {
					require.Equal(t, [4]int{1, 2, 5, 1}, look(ctx))
					return streampool.UnpinFlow(pin)
				}, streampool.ContinueFlow(pin)))
				require.Eventually(t, func() bool { return ends.Load() == 3 }, 5*time.Second, 100*time.Microsecond)
				return bare.Start(ctx)
			}), streampool.EndFlows()).Partition(part.Value(5))
			for v := 1; v <= 3; v++ {
				require.NoError(t, streampool.WithFlow(ctx, func(ctx context.Context) error {
					return f.Submit(ctx, v)
				}, item.Value(v), tag.FollowUpFn(func(context.Context) error { ends.Add(1); return nil })))
				want := []int32{1, 1, 2}[v-1]
				require.Eventually(t, func() bool { return ends.Load() == want }, 5*time.Second, 100*time.Microsecond)
			}
			return nil
		}))
		require.EqualValues(t, 3, ends.Load())
	}
	require.Panics(t, func() {
		streampool.NewTaskLauncher(func(context.Context) error { return nil }, streampool.EndFlows())
	})
	require.Panics(t, func() {
		streampool.NewFnSkimmer(func(context.Context, int, error) error { return nil }, streampool.EndFlows())
	})
}

// A submit from an accumulate to a resequencer carries what one to a launcher carries:
// the tags of all items, whose follow-ups wait for the handler, and no value of one.
func TestResequencer_FromAnAccumulate(t *testing.T) {
	item, tag := streampool.NewFlowKey[int](), streampool.NewFlowTag()
	var ends, handled atomic.Int32
	require.NoError(t, runPool(t, func(ctx context.Context) error {
		w := streampool.NewWave(ctx)
		r := streampool.NewFnResequencer(0, func(ctx context.Context, _ streampool.Position, v int, _ error) error {
			_, ok := item.From(ctx)
			require.Equal(t, v == 0, ok)
			require.True(t, tag.InFlow(ctx))
			require.Zero(t, ends.Load())
			handled.Add(1)
			return nil
		}).In(w)
		f := streampool.NewFunnel(factoryOf(func(ctx context.Context, v int) (streampool.FlushPlan, error) {
			if v == 0 {
				return streampool.FlushAtClose(), nil
			}
			return streampool.Discard(), r.Submit(ctx, 1, 1)
		}, nil)).In(w)
		followUp := tag.FollowUpFn(func(context.Context) error {
			require.EqualValues(t, 2, handled.Load())
			ends.Add(1)
			return nil
		})
		for v := range 2 {
			require.NoError(t, streampool.WithFlow(ctx, func(ctx context.Context) error {
				return f.Submit(ctx, v)
			}, item.Value(v), followUp))
		}
		require.Zero(t, ends.Load())
		return streampool.WithFlow(ctx, func(ctx context.Context) error {
			return r.Submit(ctx, 0, 0)
		}, item.Value(5), tag.Infuse())
	}))
	require.EqualValues(t, 2, ends.Load())
}

// The follow-up of an item's value waits for work of a pool in the accumulate that a
// panic left running.
func TestFunnelFlow_PoolInAccumulatePanics(t *testing.T) {
	item := streampool.NewFlowKey[int]()
	var ended atomic.Bool
	started, release := make(chan struct{}), make(chan struct{})
	seen := make(chan bool, 1)
	err := runPool(t, func(ctx context.Context) error {
		f := streampool.NewFunnel(factoryOf(func(ctx context.Context, _ int) (streampool.FlushPlan, error) {
			defer func() { _ = recover() }()
			return streampool.Discard(), streampool.WithPool(ctx, func(ctx context.Context) error {
				require.NoError(t, streampool.NewTaskLauncher(func(ctx context.Context) error {
					close(started)
					<-release
					_, ok := item.From(ctx)
					seen <- ok && !ended.Load()
					return nil
				}).Start(ctx))
				<-started
				panic("unwinds the pool")
			})
		}, nil)).In(streampool.NewWave(ctx))
		return streampool.WithFlow(ctx, func(ctx context.Context) error {
			return f.Submit(ctx, 1)
		}, item.FollowUpFn(3, func(context.Context, int) error { ended.Store(true); return nil }))
	})
	close(release)
	require.True(t, <-seen)
	require.NoError(t, err)
}
