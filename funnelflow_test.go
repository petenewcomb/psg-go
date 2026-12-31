// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/petenewcomb/streampool"
	"github.com/stretchr/testify/require"
)

// runInFlow is runInScope within a [streampool.WithFlow].
func runInFlow(t *testing.T, opts []streampool.FlowOption, fn func(ctx context.Context) error) error {
	t.Helper()
	return streampool.WithFlow(context.Background(), func(ctx context.Context) error {
		return streampool.Run(ctx, fn)
	}, opts...)
}

// What the contexts of a funnel show and what is submitted from them carries: values
// only of the scope and the partition, and the tags of all items. An accumulate shows its
// item, with the partition's options in front. An option of WithFlow in it acts on both.
func TestFunnelFlow_ShowsAndCarries(t *testing.T) {
	eachFunnelKind(t, func(t *testing.T, newFunnel newFunnelFn) {
		t.Helper()
		scope, item, part := streampool.NewFlowKey[int](), streampool.NewFlowKey[int](), streampool.NewFlowKey[int]()
		tags := []streampool.FlowTag{streampool.NewFlowTag(), streampool.NewFlowTag()}
		partTag := streampool.NewFlowTag()
		type saw struct {
			scope, item, part int
			tag0, tag1        bool
			partTag           bool
		}
		look := func(ctx context.Context) (s saw) {
			s.scope, _ = scope.From(ctx)
			s.item, _ = item.From(ctx)
			s.part, _ = part.From(ctx)
			s.tag0, s.tag1, s.partTag = tags[0].InFlow(ctx), tags[1].InFlow(ctx), partTag.InFlow(ctx)
			return s
		}
		for _, partition := range []bool{false, true} {
			// p removes what only a partition gives.
			p := func(s saw) saw {
				if !partition {
					s.part, s.partTag = 0, false
				}
				return s
			}
			var carried, shown []saw
			around := []streampool.FlowOption{scope.Value(1), part.Value(0)}
			require.NoError(t, runInFlow(t, around, func(ctx context.Context) error {
				sink := streampool.NewFnSkimmer(func(ctx context.Context, _ int, _ error) error {
					carried = append(carried, look(ctx))
					return nil
				})
				f := newFunnel(factoryOf(func(ctx context.Context, v int) (streampool.FlushPlan, error) {
					shown = append(shown, look(ctx))
					require.NoError(t, sink.Submit(ctx, v))
					require.NoError(t, streampool.WithFlow(ctx, func(ctx context.Context) error {
						shown = append(shown, look(ctx))
						return sink.Submit(ctx, v)
					}, tags[0].Suppress(), item.Value(9)))
					return streampool.FlushAtClose(), nil
				}, func(ctx context.Context) error {
					shown = append(shown, look(ctx))
					return sink.Submit(ctx, 0)
				}))
				if partition {
					f = f.Partition(part.Value(4)).Partition(part.Value(5), partTag.Infuse())
				}
				w := streampool.NewWave(ctx)
				for v := range 2 {
					// The second item has nothing from the scope, and a value of the partition's key.
					first := append(make([]streampool.FlowOption, 0, 4), item.Value(7)) //nolint:mnd // at most 4
					if v == 1 {
						first = append(first[:0], streampool.Disconnect(), item.Value(8))
						if partition {
							first = append(first, part.Value(6))
						}
					}
					require.NoError(t, streampool.WithFlow(ctx, func(ctx context.Context) error {
						return f.In(w).Submit(ctx, v)
					}, append(first, tags[v].Infuse())...))
					require.NoError(t, streampool.TrySkimAll(ctx))
				}
				return w.Drain(ctx)
			}))
			require.Equal(t, []saw{
				p(saw{scope: 1, item: 7, part: 5, tag0: true, partTag: true}),
				p(saw{scope: 1, item: 9, part: 5, partTag: true}),
				p(saw{item: 8, part: 5, tag1: true, partTag: true}),
				p(saw{item: 9, part: 5, tag1: true, partTag: true}),
				p(saw{scope: 1, part: 5, tag0: true, tag1: true, partTag: true}),
			}, shown)
			require.Equal(t, []saw{
				p(saw{scope: 1, part: 5, tag0: true, partTag: true}),
				p(saw{scope: 1, item: 9, part: 5, partTag: true}),
				p(saw{scope: 1, part: 5, tag0: true, tag1: true, partTag: true}),
				p(saw{scope: 1, item: 9, part: 5, tag1: true, partTag: true}),
				p(saw{scope: 1, part: 5, tag0: true, tag1: true, partTag: true}),
			}, carried)
		}
	})
}

// A follow-up of a tag waits for what the instance submits, from Accumulate as well as
// from Flush. The follow-up of a value waits only for its item.
func TestFunnelFlow_FollowUps(t *testing.T) {
	for _, discard := range []bool{false, true} {
		tag, own := streampool.NewFlowTag(), streampool.NewFlowKey[int]()
		var written atomic.Bool
		var tagEnds, ownEnds atomic.Int32
		require.NoError(t, runInScope(t, func(ctx context.Context) error {
			write := streampool.NewTaskLauncher(func(context.Context) error {
				written.Store(true)
				return nil
			})
			f := streampool.NewFunnel(factoryOf(func(ctx context.Context, v int) (streampool.FlushPlan, error) {
				require.Eventually(t, func() bool { return int(ownEnds.Load()) == v }, 5*time.Second, 100*time.Microsecond)
				if v == 2 && discard {
					return streampool.Discard(), write.Start(ctx)
				}
				return streampool.FlushAtClose(), nil
			}, write.Start))
			for v := range 3 {
				require.NoError(t, streampool.WithFlow(ctx, func(ctx context.Context) error {
					return f.Submit(ctx, v)
				},
					tag.FollowUpFn(func(context.Context) error {
						require.True(t, written.Load())
						tagEnds.Add(1)
						return nil
					}),
					own.FollowUpFn(7, func(context.Context, int) error { ownEnds.Add(1); return nil }),
				))
			}
			return nil
		}))
		require.EqualValues(t, 3, tagEnds.Load())
		require.EqualValues(t, 3, ownEnds.Load())
	}
}

// A follow-up of a partition runs once for each instance, however that ends, after all
// that the instance submitted. Its error goes to the drain.
func TestFunnelFlow_PartitionFollowUps(t *testing.T) {
	eachFunnelKind(t, func(t *testing.T, newFunnel newFunnelFn) {
		t.Helper()
		key, tag := streampool.NewFlowKey[int](), streampool.NewFlowTag()
		scopeEnds, errEnd := false, errors.New("end")
		for how, end := range map[string]func() (streampool.FlushPlan, bool){
			"discards": func() (streampool.FlushPlan, bool) { return streampool.Discard(), false },
			"flushes":  func() (streampool.FlushPlan, bool) { return streampool.FlushAt(time.Now()), false },
			"panic":    func() (streampool.FlushPlan, bool) { return streampool.FlushPlan{}, true },
		} {
			const instances, items = 5, 4
			var writing, keyEnds, tagEnds, anonEnds atomic.Int32
			errs := 0
			// pump handles what is there, and counts the errors of the follow-up.
			pump := func(ctx context.Context) {
				for errors.Is(streampool.TrySkimAll(ctx), errEnd) {
					errs++
				}
			}
			require.NoError(t, runInFlow(t, []streampool.FlowOption{streampool.FlowFollowUpFn(func(context.Context) error {
				scopeEnds = true
				return nil
			})}, func(ctx context.Context) error {
				write := streampool.NewTaskLauncher(func(context.Context) error {
					time.Sleep(time.Millisecond)
					writing.Add(-1)
					return nil
				})
				made := make([]int, 0, instances+1)
				f := newFunnel(streampool.NewAccumulatorFactory(func() streampool.Accumulator[int] {
					made = append(made, 0)
					n := &made[len(made)-1]
					return streampool.NewAccumulator(func(ctx context.Context, _ int, _ error) (streampool.FlushPlan, error) {
						writing.Add(1)
						require.NoError(t, write.Start(ctx))
						*n++
						if *n < items {
							return streampool.FlushAtClose(), nil
						}
						plan, panics := end()
						if panics {
							panic("boom")
						}
						return plan, nil
					}, nil)
				})).Partition(
					key.FollowUpFn(3, func(ctx context.Context, v int) error {
						require.Equal(t, 3, v)
						keyEnds.Add(1)
						return nil
					}),
					tag.FollowUpFn(func(context.Context) error { tagEnds.Add(1); return errEnd }),
					streampool.FlowFollowUpFn(func(ctx context.Context) error {
						require.True(t, tag.InFlow(ctx))
						_, ok := key.From(ctx)
						require.True(t, ok)
						anonEnds.Add(1)
						return nil
					}),
				)
				for i := range instances * items {
					func() {
						defer func() { require.Equal(t, how == "panic" && i%items == items-1, recover() != nil) }()
						require.NoError(t, f.Submit(ctx, i))
					}()
					if (i+1)%items == 0 {
						// The outermost follow-up waits also for the error of the one inside it.
						deadline := time.Now().Add(5 * time.Second)
						for int(keyEnds.Load()) < (i+1)/items && time.Now().Before(deadline) {
							pump(ctx)
						}
						require.EqualValues(t, (i+1)/items, keyEnds.Load(), how)
						require.Zero(t, writing.Load())
					}
				}
				return nil
			}))
			require.Equal(t, instances, errs, how)
			require.Equal(t, instances, int(keyEnds.Load()), how)
			require.Equal(t, instances, int(tagEnds.Load()), how)
			require.Equal(t, instances, int(anonEnds.Load()), how)
			require.True(t, scopeEnds)
		}
	})
}

// A value that an accumulate submitted is dropped with its scope. The follow-ups that wait
// for it see the flow of the instance, and not that of the item.
func TestFunnelFlow_DroppedSubmits(t *testing.T) {
	tag, item := streampool.NewFlowTag(), streampool.NewFlowKey[int]()
	var ends atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	require.ErrorIs(t, streampool.Run(ctx, func(ctx context.Context) error {
		sink := streampool.NewFnSkimmer(func(context.Context, int, error) error {
			t.Error("the value is not handled")
			return nil
		})
		f := streampool.NewFunnel(factoryOf(func(ctx context.Context, v int) (streampool.FlushPlan, error) {
			return streampool.Discard(), sink.Submit(ctx, v)
		}, nil)).Partition(tag.Infuse(), streampool.FlowFollowUpFn(func(ctx context.Context) error {
			_, ok := item.From(ctx)
			if ok || !tag.InFlow(ctx) {
				t.Error("not the flow of the instance")
			}
			ends.Add(1)
			return nil
		}))
		defer cancel()
		return streampool.WithFlow(ctx, func(ctx context.Context) error { return f.Submit(ctx, 1) }, item.Value(1))
	}), context.Canceled)
	require.EqualValues(t, 1, ends.Load())
}

// A tag's own follow-up runs once for an instance, whoever brings the tag: the scope, the
// partition or the items.
func TestFunnelFlow_PartitionOwnFollowUpOfATag(t *testing.T) {
	for _, tc := range []struct {
		scope, partition bool
		want             int32
	}{{false, true, 2}, {true, true, 1}, {true, false, 1}} {
		var ends atomic.Int32
		tag := streampool.NewFlowTag(streampool.FlowFollowUpFn(func(context.Context) error { ends.Add(1); return nil }))
		var opts []streampool.FlowOption
		if tc.scope {
			opts = append(opts, tag.Infuse())
		}
		require.NoError(t, runInFlow(t, opts, func(ctx context.Context) error {
			f := streampool.NewFunnel(factoryOf(func(ctx context.Context, v int) (streampool.FlushPlan, error) {
				require.True(t, tag.InFlow(ctx) || tc.scope && !tc.partition)
				if v == 2 {
					return streampool.Discard(), nil
				}
				return streampool.FlushAtClose(), nil
			}, func(ctx context.Context) error {
				require.True(t, tag.InFlow(ctx))
				return nil
			}))
			if tc.partition {
				f = f.Partition(tag.Infuse())
			}
			for v := range 6 { // two instances
				// Every second item has a flow of its own that took on the tag.
				itemOpts := []streampool.FlowOption{streampool.Disconnect()}
				if v%2 == 0 {
					itemOpts = append(itemOpts, tag.Infuse())
				}
				require.NoError(t, streampool.WithFlow(ctx, func(ctx context.Context) error {
					return f.Submit(ctx, v)
				}, itemOpts...))
			}
			return nil
		}))
		require.Equal(t, tc.want, ends.Load(), "%+v", tc)
	}
}

func TestFunnel_PartitionOptions(t *testing.T) {
	key, tag := streampool.NewFlowKey[int](), streampool.NewFlowTag()
	f := streampool.NewFunnel(factoryOf(nil, nil))
	pin := streampool.PinFlow(context.Background())
	for _, o := range []streampool.FlowOption{
		{}, key.Suppress(), tag.Suppress(), streampool.Disconnect(), streampool.ContinueFlow(pin),
	} {
		require.Panics(t, func() { f.Partition(key.Value(1), o) })
	}
	require.NoError(t, streampool.UnpinFlow(pin))
}

// Work of a scope that a panic has unwound can still make an instance, when the flow of
// the scope has ended. The instance is then without it.
func TestFunnelFlow_AfterATerminatedScope(t *testing.T) {
	for range 200 {
		key := streampool.NewFlowKey[int]()
		started, done := make(chan struct{}), make(chan struct{})
		var ends atomic.Int32
		require.PanicsWithValue(t, "boom", func() {
			_ = runInFlow(t, []streampool.FlowOption{
				key.FollowUpFn(1, func(context.Context, int) error { ends.Add(1); return nil }),
			}, func(ctx context.Context) error {
				f := streampool.NewFunnel(factoryOf(func(context.Context, int) (streampool.FlushPlan, error) {
					return streampool.Discard(), nil
				}, nil))
				require.NoError(t, streampool.WithFlow(ctx, func(ctx context.Context) error {
					return streampool.NewTaskLauncher(func(ctx context.Context) error {
						defer close(done)
						close(started)
						for range 100 {
							if f.Submit(ctx, 1) != nil {
								break
							}
						}
						return nil
					}).Start(ctx)
				}, streampool.Disconnect()))
				<-started
				panic("boom")
			})
		})
		<-done
		require.Eventually(t, func() bool { return ends.Load() == 1 }, 5*time.Second, 100*time.Microsecond)
	}
}

// In an accumulate, a pin takes the flow that the context shows, and the origin of a
// flush shows the item that it belongs to.
//
//nolint:contextcheck // a pin has a context of its own
func TestFunnelFlow_PinAndOrigin(t *testing.T) {
	item, tag := streampool.NewFlowKey[int](), streampool.NewFlowTag()
	var ends atomic.Int32
	require.NoError(t, runInScope(t, func(ctx context.Context) error {
		var pins []context.Context
		w := streampool.NewWave(ctx)
		f := streampool.NewFunnel(factoryOf(func(ctx context.Context, _ int) (streampool.FlushPlan, error) {
			pins = append(pins, streampool.PinFlow(ctx))
			return streampool.FlushAtClose(), nil
		}, func(ctx context.Context) error {
			_, ok := item.From(ctx)
			require.False(t, ok)
			origin, ok := streampool.OriginFlow(ctx)
			require.True(t, ok)
			v, ok := item.From(origin)
			require.True(t, ok)
			require.Zero(t, v)
			return nil
		})).In(w)
		for v := range 3 {
			require.NoError(t, streampool.WithFlow(ctx, func(ctx context.Context) error {
				return f.Submit(ctx, v)
			}, item.Value(v), tag.FollowUpFn(func(context.Context) error { ends.Add(1); return nil })))
		}
		require.NoError(t, w.Drain(ctx))
		for i, p := range pins {
			// The pin holds up the follow-up of its item only.
			require.Eventually(t, func() bool { return int(ends.Load()) == i }, 5*time.Second, 100*time.Microsecond)
			v, ok := item.From(p)
			require.True(t, ok)
			require.Equal(t, i, v)
			require.NoError(t, streampool.UnpinFlow(p))
		}
		return nil
	}))
	require.EqualValues(t, 3, ends.Load())
}

// The origin of a task that an accumulate launched shows the flow of the item, also when
// the item's own WithFlow call has long ended.
func TestFunnelFlow_OriginOutlivesTheItem(t *testing.T) {
	item, other := streampool.NewFlowKey[int](), streampool.NewFlowKey[int]()
	require.NoError(t, runInScope(t, func(ctx context.Context) error {
		release := make(chan struct{})
		look := streampool.NewFnLauncher(func(ctx context.Context, v int, _ error) error {
			<-release
			origin, ok := streampool.OriginFlow(ctx)
			require.True(t, ok)
			got, ok := item.From(origin)
			require.True(t, ok)
			require.Equal(t, v, got)
			return nil
		})
		f := streampool.NewFunnel(factoryOf(func(ctx context.Context, v int) (streampool.FlushPlan, error) {
			return streampool.FlushAtClose(), look.Submit(ctx, v)
		}, nil))
		for v := range 20 {
			require.NoError(t, streampool.WithFlow(ctx, func(ctx context.Context) error {
				return f.Submit(ctx, v)
			}, item.Value(v)))
		}
		for range 100 {
			nothing := func(context.Context) error { return nil }
			require.NoError(t, streampool.WithFlow(ctx, nothing, other.Value(-1), other.Value(-2)))
		}
		close(release)
		return nil
	}))
}
