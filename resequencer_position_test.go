// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/petenewcomb/streampool"
	"github.com/stretchr/testify/require"
)

func TestResequencer_LateAndMissing(t *testing.T) {
	for _, tc := range []struct {
		name   string
		opts   []streampool.Option
		submit []uint64
		before string // what is delivered before the close
		after  string
	}{
		{"in order", nil, []uint64{0, 1, 2}, "0 1 2 ", ""},
		{"both wait", nil, []uint64{1, 1, 2, 0}, "0 1 1late 2 ", ""},
		{"duplicate after its turn", nil, []uint64{0, 1, 0, 2}, "0 1 0late 2 ", ""},
		{"gaps at the close", nil, []uint64{7, 0, 3, 4, 3}, "0 ", "3-2 3late 4 7-2 "},
		{
			"MaxPending", []streampool.Option{streampool.MaxPending(2)},
			[]uint64{5, 3, 9, 0, 6, 4, 7}, "3-3 0late 5-1 6 4late 7 ", "9-1 ",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got string
			require.NoError(t, runInScope(t, func(ctx context.Context) error {
				w := streampool.NewWave(ctx)
				r := streampool.NewFnResequencer(0, func(_ context.Context, at streampool.Position, v uint64, _ error) error {
					require.Equal(t, v, at.Seq)
					got += fmt.Sprint(v)
					if at.Late() {
						got += "late"
						require.Zero(t, at.Missing())
					}
					if at.Missing() > 0 {
						got += fmt.Sprint("-", at.Missing())
					}
					got += " "
					return nil
				}, tc.opts...).In(w)
				for _, v := range tc.submit {
					require.NoError(t, r.Submit(ctx, v, v))
				}
				require.Equal(t, tc.before, got)
				return w.Drain(ctx)
			}))
			require.Equal(t, tc.before+tc.after, got)
		})
	}
}

// A stream is put together from chunks that overlap and repeat, in any order.
func TestRangeResequencer_Overlaps(t *testing.T) {
	const size = 200
	stream := make([]byte, size)
	for i := range stream {
		stream[i] = byte(i)
	}
	for seed := range uint64(200) {
		rnd := rand.New(rand.NewPCG(seed, 1)) //nolint:gosec // a test
		type chunk struct{ offset, length uint64 }
		var chunks []chunk
		for end := uint64(0); end < size; {
			back := min(end, rnd.Uint64N(12))
			c := chunk{end - back, back + rnd.Uint64N(12)}
			c.length = min(c.length, size-c.offset)
			end = max(end, c.offset+c.length)
			chunks = append(chunks, c)
			if rnd.IntN(4) == 0 {
				chunks = append(chunks, c)
			}
		}
		rnd.Shuffle(len(chunks), func(i, j int) { chunks[i], chunks[j] = chunks[j], chunks[i] })
		var got []byte
		calls := 0
		require.NoError(t, runInScope(t, func(ctx context.Context) error {
			r := streampool.NewFnRangeResequencer(0, func(_ context.Context, at streampool.Range, v []byte, _ error) error {
				calls++
				require.Zero(t, at.Missing())
				require.EqualValues(t, len(got), at.Next)
				require.Equal(t, at.Late(), at.Offset < at.Next)
				got = append(got, v[at.Overlap():]...)
				return nil
			})
			for _, c := range chunks {
				require.NoError(t, r.Submit(ctx, c.offset, c.length, stream[c.offset:c.offset+c.length]))
			}
			require.Len(t, chunks, calls, "before the close")
			return nil
		}))
		require.Equal(t, stream, got)
	}
}

func TestRange(t *testing.T) {
	for _, tc := range []struct {
		r                streampool.Range
		late             bool
		missing, overlap uint64
	}{
		{streampool.Range{Offset: 5, Length: 3, Next: 5}, false, 0, 0},
		{streampool.Range{Offset: 5, Length: 3, Next: 2}, false, 3, 0},
		{streampool.Range{Offset: 5, Length: 3, Next: 6}, true, 0, 1},
		{streampool.Range{Offset: 5, Length: 3, Next: 20}, true, 0, 3},
		{streampool.Range{Offset: 5, Length: 0, Next: 6}, true, 0, 0},
		{streampool.Range{Offset: 0, Length: math.MaxUint64, Next: math.MaxUint64}, true, 0, math.MaxUint64},
	} {
		require.Equal(t, tc.late, tc.r.Late(), "%+v", tc.r)
		require.Equal(t, tc.missing, tc.r.Missing(), "%+v", tc.r)
		require.Equal(t, tc.overlap, tc.r.Overlap(), "%+v", tc.r)
	}
}

// After MaxDelay the sequence goes on without another submit, and the value that was
// missing is late. An error of the handler from there reaches the drain.
func TestResequencer_MaxDelay(t *testing.T) {
	errNot := errors.New("not taken")
	const delay = 20 * time.Millisecond
	got := make(chan streampool.Position, 10)
	fail := true
	err := runInScope(t, func(ctx context.Context) error {
		w := streampool.NewWave(ctx)
		r := streampool.NewFnResequencer(0, func(_ context.Context, at streampool.Position, _ int, _ error) error {
			if at.Seq == 6 && fail {
				fail = false
				return errNot
			}
			got <- at
			return nil
		}, streampool.MaxDelay(delay)).In(w)
		next := func() streampool.Position {
			select {
			case at := <-got:
				return at
			case <-time.After(5 * time.Second):
				require.Fail(t, "nothing delivered")
				return streampool.Position{}
			}
		}
		start := time.Now()
		require.NoError(t, r.Submit(ctx, 2, 0))
		require.NoError(t, r.Submit(ctx, 1, 0))
		require.Equal(t, streampool.Position{Seq: 1, Next: 0}, next())
		require.GreaterOrEqual(t, time.Since(start), delay)
		require.Equal(t, streampool.Position{Seq: 2, Next: 2}, next())
		require.NoError(t, r.Submit(ctx, 0, 0))
		require.Equal(t, streampool.Position{Seq: 0, Next: 3}, next())

		require.NoError(t, r.Submit(ctx, 6, 0))
		var err error
		for deadline := time.Now().Add(5 * time.Second); err == nil && time.Now().Before(deadline); {
			err = streampool.TrySkimAll(ctx)
		}
		require.ErrorIs(t, err, errNot)
		require.NoError(t, r.Submit(ctx, 7, 0)) // offers 6 again
		require.Equal(t, streampool.Position{Seq: 6, Next: 3}, next())
		require.Equal(t, streampool.Position{Seq: 7, Next: 7}, next())
		return w.Drain(ctx)
	})
	require.NoError(t, err)
	require.Empty(t, got)
}

// The sequence goes on where it was, however often a delay ends.
func TestResequencer_MaxDelayKeepsTheSequence(t *testing.T) {
	const n = 3000
	var reached uint64
	count := 0
	require.NoError(t, runInScope(t, func(ctx context.Context) error {
		r := streampool.NewFnResequencer(0, func(_ context.Context, at streampool.Position, _ int, _ error) error {
			if at.Next < reached {
				return fmt.Errorf("the sequence went back from %d to %d", reached, at.Next)
			}
			reached = max(at.Next, at.Seq+1)
			count++
			return nil
		}, streampool.MaxDelay(20*time.Microsecond))
		for i := range uint64(n) {
			require.NoError(t, r.Submit(ctx, 2*i+1, 0)) // each after a gap
			if i%3 == 0 {
				time.Sleep(time.Duration(i%50) * time.Microsecond)
			}
		}
		return nil
	}))
	require.Equal(t, n, count)
}

func TestResequencer_Options(t *testing.T) {
	for _, opt := range []streampool.Option{streampool.MaxDelay(1), streampool.MaxPending(1)} {
		discard := factoryOf(func(context.Context, int) (streampool.FlushPlan, error) {
			return streampool.Discard(), nil
		}, nothing)
		for _, f := range []func(){
			func() { streampool.NewTaskLauncher(nothing, opt) },
			func() { streampool.NewErrSkimmer(func(context.Context, error) error { return nil }, opt) },
			func() { streampool.NewFunnel(discard, opt) },
		} {
			require.PanicsWithValue(t, "streampool: MaxDelay and MaxPending are options of resequencers", f)
		}
	}
	require.Panics(t, func() { streampool.MaxDelay(0) })
	require.Panics(t, func() { streampool.MaxPending(0) })
}
