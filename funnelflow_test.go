// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool_test

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/petenewcomb/streampool"
	"github.com/stretchr/testify/require"
)

// What a flush sees of the values and tags of its items.
func TestFunnelFlow_Shared(t *testing.T) {
	key, other := streampool.NewFlowKey[any](), streampool.NewFlowKey[int]()
	slice := []int{1}
	type saw struct {
		val any
		ok  bool
	}
	for name, tc := range map[string]struct {
		around []streampool.FlowOption
		items  [][]streampool.FlowOption
		want   saw
	}{
		"one item":         {nil, [][]streampool.FlowOption{{key.Value(1)}}, saw{1, true}},
		"equal":            {nil, [][]streampool.FlowOption{{key.Value(1)}, {key.Value(1)}, {key.Value(1)}}, saw{1, true}},
		"different":        {nil, [][]streampool.FlowOption{{key.Value(1)}, {key.Value(2)}}, saw{}},
		"the last has it":  {nil, [][]streampool.FlowOption{{other.Value(1)}, {key.Value(2)}}, saw{}},
		"the first has it": {nil, [][]streampool.FlowOption{{key.Value(1)}, {other.Value(1)}}, saw{}},
		"enclosing": {[]streampool.FlowOption{key.Value(1)},
			[][]streampool.FlowOption{nil, {other.Value(1)}}, saw{1, true}},
		"one shadows": {[]streampool.FlowOption{key.Value(1)},
			[][]streampool.FlowOption{nil, {key.Value(2)}}, saw{}},
		"all shadow, equal": {[]streampool.FlowOption{key.Value(1)},
			[][]streampool.FlowOption{{key.Value(2)}, {key.Value(2)}}, saw{2, true}},
		"all shadow, different": {[]streampool.FlowOption{key.Value(1)},
			[][]streampool.FlowOption{{key.Value(2)}, {key.Value(3)}}, saw{}},
		"one shadows with an equal one": {[]streampool.FlowOption{key.Value(1)},
			[][]streampool.FlowOption{{key.Value(1)}, nil}, saw{1, true}},
		"not comparable, two attachments": {nil,
			[][]streampool.FlowOption{{key.Value(slice)}, {key.Value(slice)}}, saw{}},
		"not comparable, enclosing": {[]streampool.FlowOption{key.Value(slice)},
			[][]streampool.FlowOption{nil, nil}, saw{slice, true}},
		"not comparable, copied by Suppress": {[]streampool.FlowOption{other.Value(1), key.Value(slice)},
			[][]streampool.FlowOption{{other.Suppress()}, nil, {other.Suppress()}}, saw{slice, true}},
		"suppressed in one": {[]streampool.FlowOption{key.Value(1)},
			[][]streampool.FlowOption{nil, {key.Suppress()}}, saw{}},
	} {
		t.Run(name, func(t *testing.T) {
			var got saw
			tags := []streampool.FlowTag{streampool.NewFlowTag(), streampool.NewFlowTag(), streampool.NewFlowTag()}
			require.NoError(t, runPool(t, func(ctx context.Context) error {
				return streampool.WithFlow(ctx, func(ctx context.Context) error {
					w := streampool.NewWave(ctx)
					f := streampool.NewFunnel(factoryOf(func(context.Context, int) (streampool.FlushPlan, error) {
						return streampool.FlushAtClose(), nil
					}, func(ctx context.Context) error {
						got.val, got.ok = key.From(ctx)
						for i := range tc.items {
							require.True(t, tags[i].InFlow(ctx))
						}
						return nil
					})).In(w)
					for i, opts := range tc.items {
						require.NoError(t, streampool.WithFlow(ctx, func(ctx context.Context) error {
							return f.Submit(ctx, i)
						}, append(opts, tags[i].Infuse())...))
					}
					return w.Drain(ctx)
				}, tc.around...)
			}))
			require.Equal(t, tc.want, got)
		})
	}
}

// The context of an accumulate shows its own item. What is submitted from it carries
// the tags of the whole batch, and the value of an item only if all have it. An option
// of WithFlow acts on both.
func TestFunnelFlow_SubmitsCarryTheBatch(t *testing.T) {
	eachFunnelKind(t, func(t *testing.T, newFunnel newFunnelFn) {
		t.Helper()
		item, all, added := streampool.NewFlowKey[int](), streampool.NewFlowKey[int](), streampool.NewFlowKey[int]()
		tags := []streampool.FlowTag{streampool.NewFlowTag(), streampool.NewFlowTag()}
		addedTag := streampool.NewFlowTag()
		type saw struct{ item, all, added, tag0, tag1, addedTag bool }
		look := func(ctx context.Context) saw {
			_, i := item.From(ctx)
			_, a := all.From(ctx)
			_, d := added.From(ctx)
			return saw{i, a, d, tags[0].InFlow(ctx), tags[1].InFlow(ctx), addedTag.InFlow(ctx)}
		}
		var carried []saw
		require.NoError(t, runPool(t, func(ctx context.Context) error {
			sink := streampool.NewFnSkimmer(func(ctx context.Context, _ int, _ error) error {
				carried = append(carried, look(ctx))
				return nil
			})
			f := newFunnel(factoryOf(func(ctx context.Context, v int) (streampool.FlushPlan, error) {
				require.Equal(t, saw{item: true, all: true, tag0: v == 0, tag1: v == 1}, look(ctx))
				require.NoError(t, sink.Submit(ctx, v))
				require.NoError(t, streampool.WithFlow(ctx, func(ctx context.Context) error {
					require.Equal(t, saw{all: true, added: true, tag1: v == 1, addedTag: true}, look(ctx))
					return sink.Submit(ctx, v)
				}, item.Suppress(), tags[0].Suppress(), added.Value(1), addedTag.Infuse()))
				require.NoError(t, streampool.WithFlow(ctx, func(ctx context.Context) error {
					require.Equal(t, saw{}, look(ctx))
					return sink.Submit(ctx, v)
				}, streampool.Disconnect()))
				return streampool.FlushAtClose(), nil
			}, nil))
			for v := range 2 {
				require.NoError(t, streampool.WithFlow(ctx, func(ctx context.Context) error {
					return f.Submit(ctx, v)
				}, item.Value(v), all.Value(7), tags[v].Infuse()))
				// Here, as a handler of an item without a flow sees that of the pump.
				require.NoError(t, streampool.TrySkimAll(ctx))
			}
			return nil
		}))
		require.Equal(t, []saw{
			{item: true, all: true, tag0: true},
			{all: true, added: true, addedTag: true},
			{},
			{all: true, tag0: true, tag1: true},
			{all: true, added: true, tag1: true, addedTag: true},
			{},
		}, carried)
	})
}

// A follow-up of a tag waits for what the batch submits, from Accumulate as well as from
// Flush. The follow-up of a value waits as long as the batch shows the value.
func TestFunnelFlow_FollowUps(t *testing.T) {
	for _, discard := range []bool{false, true} {
		tag, own, same := streampool.NewFlowTag(), streampool.NewFlowKey[int](), streampool.NewFlowKey[int]()
		var written atomic.Bool
		var tagEnds, sameEnds, ownEnds atomic.Int32
		var ownBeforeEnd int32
		ownEnded := make(chan struct{})
		require.NoError(t, runPool(t, func(ctx context.Context) error {
			write := streampool.NewTaskLauncher(func(context.Context) error {
				written.Store(true)
				return nil
			})
			afterWrite := func(n *atomic.Int32) {
				require.True(t, written.Load())
				n.Add(1)
			}
			f := streampool.NewFunnel(factoryOf(func(ctx context.Context, v int) (streampool.FlushPlan, error) {
				switch {
				case v < 2:
					return streampool.FlushAtClose(), nil
				case v == 2:
					<-ownEnded // of items 0 and 1, as the batch does not show their values
					ownBeforeEnd = ownEnds.Load()
				}
				if discard {
					return streampool.Discard(), write.Start(ctx)
				}
				return streampool.FlushAtClose(), nil
			}, write.Start))
			for v := range 3 {
				require.NoError(t, streampool.WithFlow(ctx, func(ctx context.Context) error {
					return f.Submit(ctx, v)
				},
					tag.FollowUpFn(func(context.Context) error { afterWrite(&tagEnds); return nil }),
					same.FollowUpFn(7, func(context.Context, int) error { afterWrite(&sameEnds); return nil }),
					own.FollowUpFn(v, func(context.Context, int) error {
						if ownEnds.Add(1) == 2 {
							close(ownEnded)
						}
						return nil
					}),
				))
			}
			return nil
		}))
		require.EqualValues(t, 3, tagEnds.Load())
		require.EqualValues(t, 3, sameEnds.Load())
		require.EqualValues(t, 3, ownEnds.Load())
		require.EqualValues(t, 2, ownBeforeEnd)
	}
}

// In an accumulate, a pin takes the flow that the context shows, and the origin of a
// flush shows the item that it belongs to.
//
//nolint:contextcheck // a pin has a context of its own
func TestFunnelFlow_PinAndOrigin(t *testing.T) {
	item, tag := streampool.NewFlowKey[int](), streampool.NewFlowTag()
	var ends atomic.Int32
	require.NoError(t, runPool(t, func(ctx context.Context) error {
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
			require.EqualValues(t, i, ends.Load(), "the pin holds up the follow-up of its item only")
			v, ok := item.From(p)
			require.True(t, ok)
			require.Equal(t, i, v)
			require.NoError(t, streampool.UnpinFlow(p))
		}
		return nil
	}))
	require.EqualValues(t, 3, ends.Load())
}
