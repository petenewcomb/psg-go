// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool_test

import (
	"context"
	"errors"
	"math/rand/v2"
	"sync/atomic"
	"testing"
	"time"

	"github.com/petenewcomb/streampool"
	"github.com/stretchr/testify/require"
)

// The handler sees the flow of its own value, whichever value released it, and so does
// what it submits. The follow-up of a value runs once the handler has taken it, in the
// wave, and not at the close.
func TestResequencer_FlowOfTheValue(t *testing.T) {
	const n = 50
	key, tag := streampool.NewFlowKey[int](), streampool.NewFlowTag()
	outer := streampool.NewFlowKey[string]()
	// The handler does not see the flow of the pool for a value that has none.
	around := []streampool.FlowOption{key.Value(-1), tag.Infuse()}
	require.NoError(t, runFlowPool(t, around, func(ctx context.Context) error {
		var submitted, ended int
		var handled atomic.Int64 // the follow-ups read it on workers
		var sink streampool.Skimmer[int]
		show := func(ctx context.Context, v int) {
			got, ok := key.From(ctx)
			require.Equal(t, v%5 != 0, ok)
			require.Equal(t, ok, tag.InFlow(ctx))
			if ok {
				require.Equal(t, v, got)
			}
		}
		sink = streampool.NewFnSkimmer(func(ctx context.Context, v int, _ error) error {
			if v < 0 {
				ended++
				return nil
			}
			show(ctx, v)
			submitted++
			return nil
		})
		r := streampool.NewFnResequencer(0, func(ctx context.Context, v int, _ error) error {
			require.EqualValues(t, handled.Load(), v)
			handled.Add(1)
			show(ctx, v)
			return streampool.WithFlow(ctx, func(ctx context.Context) error {
				return sink.Submit(ctx, v)
			}, outer.Value("x"))
		})
		for _, v := range rand.Perm(n) { //nolint:gosec // a test
			submit := func(ctx context.Context) error { return r.Submit(ctx, uint64(v), v) } //nolint:gosec // small
			if v%5 == 0 {
				require.NoError(t, streampool.WithFlow(ctx, submit, streampool.Disconnect()))
				continue
			}
			require.NoError(t, streampool.WithFlow(ctx, submit, key.FollowUpFn(v, func(ctx context.Context, got int) error {
				require.Equal(t, v, got)
				require.Greater(t, handled.Load(), int64(v))
				return sink.Submit(ctx, -1) // to the wave of the resequencer
			}), tag.Infuse()))
		}
		require.EqualValues(t, n, handled.Load())
		deadline := time.Now().Add(5 * time.Second)
		for (ended < n*4/5 || submitted < n) && time.Now().Before(deadline) {
			require.NoError(t, streampool.TrySkimAll(ctx))
		}
		require.Equal(t, n, submitted)
		require.Equal(t, n*4/5, ended, "before the wave closes")
		return nil
	}))
}

// A value that the handler does not take is offered again at the next submit and at the
// close, and no later one before it.
func TestResequencer_Retry(t *testing.T) {
	errNot := errors.New("not taken")
	for _, tc := range []struct {
		fails   int // of value 1
		offered []int
	}{
		{0, []int{0, 1, 2, 3}},
		{1, []int{0, 1, 1, 2, 3}},
		{3, []int{0, 1, 1, 1, 1, 2, 3}},
		{4, []int{0, 1, 1, 1, 1}},
	} {
		tag := streampool.NewFlowTag()
		var ends atomic.Int32
		var offered []int
		fails := 0
		err := runPool(t, func(ctx context.Context) error {
			w := streampool.NewWave(ctx)
			r := streampool.NewFnResequencer(0, func(_ context.Context, v int, _ error) error {
				offered = append(offered, v)
				if v == 1 && fails < tc.fails {
					fails++
					return errNot
				}
				return nil
			}).In(w)
			task := streampool.NewFnLauncher(func(ctx context.Context, v int, _ error) error {
				return streampool.WithFlow(ctx, func(ctx context.Context) error {
					return r.Submit(ctx, uint64(v), v) //nolint:gosec // small
				}, tag.FollowUpFn(func(context.Context) error { ends.Add(1); return nil }))
			}).WithLimits(streampool.NewSemaphore(1)).In(w)
			_ = streampool.NewTaskLauncher(func(ctx context.Context) error {
				for v := range 4 {
					require.NoError(t, task.Submit(ctx, v))
				}
				return nil
			}).In(w).Start(ctx)
			var errs error
			for {
				err := w.Drain(ctx)
				errs = errors.Join(errs, err)
				if err == nil {
					return errs
				}
			}
		})
		if tc.fails == 0 {
			require.NoError(t, err)
		} else {
			require.ErrorIs(t, err, errNot)
		}
		require.Equal(t, tc.offered, offered)
		require.EqualValues(t, 4, ends.Load(), "also for a value that is dropped")
	}
}

// Values that are never delivered give up their flows.
func TestResequencer_DroppedValues(t *testing.T) {
	tag := streampool.NewFlowTag()
	var ends atomic.Int32
	errEnd := errors.New("follow-up")
	followUp := tag.FollowUpFn(func(context.Context) error { ends.Add(1); return errEnd })
	err := runPool(t, func(ctx context.Context) error {
		r := streampool.NewFnRangeResequencer(0, func(context.Context, int, error) error {
			return errors.New("not reached")
		})
		for _, offset := range []uint64{5, 7, 7} {
			require.NoError(t, streampool.WithFlow(ctx, func(ctx context.Context) error {
				return r.Submit(ctx, offset, 1, 0)
			}, followUp))
		}
		// The second value for offset 7 took the place of the first.
		require.Eventually(t, func() bool { return ends.Load() == 1 }, 5*time.Second, 100*time.Microsecond)
		return nil
	})
	require.ErrorIs(t, err, errEnd)
	require.EqualValues(t, 3, ends.Load())
}

//nolint:contextcheck // a pin has a context of its own
func TestContinueFlow(t *testing.T) {
	a, b := streampool.NewFlowKey[int](), streampool.NewFlowKey[int]()
	require.Panics(t, func() { streampool.ContinueFlow(context.Background()) })
	var ends atomic.Int32
	end := a.FollowUpFn(1, func(context.Context, int) error { ends.Add(1); return nil })
	see := func(ctx context.Context) [2]int {
		va, _ := a.From(ctx)
		vb, _ := b.From(ctx)
		return [2]int{va, vb}
	}
	var pinned, held context.Context
	var release context.CancelCauseFunc
	none := func(ctx context.Context) error {
		pinned = streampool.PinFlow(ctx)
		held, release = streampool.HoldFlow(ctx)
		return nil
	}
	require.NoError(t, streampool.WithFlow(context.Background(), none, end))
	require.NoError(t, runPool(t, func(ctx context.Context) error {
		require.Panics(t, func() { streampool.ContinueFlow(ctx) })
		return streampool.WithFlow(ctx, func(ctx context.Context) error {
			for _, from := range []context.Context{pinned, held} {
				require.NoError(t, streampool.WithFlow(ctx, func(ctx context.Context) error {
					require.Equal(t, [2]int{1, 0}, see(ctx))
					return nil
				}, streampool.ContinueFlow(from)))
				require.NoError(t, streampool.WithFlow(ctx, func(ctx context.Context) error {
					require.Equal(t, [2]int{1, 3}, see(ctx))
					return nil
				}, streampool.ContinueFlow(from), b.Value(3)))
			}
			release(nil)
			require.NoError(t, streampool.WithFlow(ctx, func(context.Context) error {
				require.NoError(t, streampool.UnpinFlow(pinned))
				require.Zero(t, ends.Load(), "the scope carries the flow")
				return nil
			}, streampool.ContinueFlow(pinned)))
			require.Eventually(t, func() bool { return ends.Load() == 1 }, 5*time.Second, 100*time.Microsecond)
			require.Equal(t, [2]int{0, 2}, see(ctx))
			return nil
		}, b.Value(2))
	}))
}
