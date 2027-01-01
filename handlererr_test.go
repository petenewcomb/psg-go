// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool_test

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/petenewcomb/streampool"
	"github.com/stretchr/testify/require"
)

// lineOf returns the file and the line of pc.
func lineOf(pc uintptr) (file string, line int) {
	f, _ := runtime.CallersFrames([]uintptr{pc}).Next()
	return f.File[strings.LastIndexByte(f.File, '/')+1:], f.Line
}

// here returns the line of its call.
func here() int {
	_, _, line, _ := runtime.Caller(1)
	return line
}

func drainHandlerError(ctx context.Context, t *testing.T) *streampool.HandlerError {
	t.Helper()
	err := streampool.Drain(ctx)
	he, ok := err.(*streampool.HandlerError) //nolint:errorlint // the outermost one is meant
	require.True(t, ok, "%T %v", err, err)
	require.NoError(t, streampool.Drain(ctx), "it is reported once")
	return he
}

// An error of each kind of user code says which op it is of, and shows the flow that the
// user code saw.
//
//nolint:contextcheck // HandlerError.Flow is not a child of the context
func TestHandlerError(t *testing.T) {
	boom := errors.New("boom")
	item := streampool.NewFlowKey[int]()
	part := streampool.NewFlowKey[string]()
	tag := streampool.NewFlowTag()
	type result struct {
		line int // or 0
		item bool
		part bool
		tag  bool
	}
	for name, run := range map[string]func(ctx context.Context) (result, error){
		"launcher": func(ctx context.Context) (result, error) {
			op, line := streampool.NewFnLauncher(func(context.Context, int, error) error { return boom }), here()
			return result{line, true, false, true}, op.Submit(ctx, 1)
		},
		"regulated": func(ctx context.Context) (result, error) {
			reg := streampool.RegulatedBy(streampool.NewRegulator())
			op, line := streampool.NewTaskLauncher(func(context.Context) error { return boom }, reg), here()
			return result{line, true, false, true}, op.Start(ctx)
		},
		"skim handler": func(ctx context.Context) (result, error) {
			op, line := streampool.NewErrSkimmer(func(_ context.Context, err error) error { return err }), here()
			return result{line, true, false, true}, op.SubmitErr(ctx, boom)
		},
		"funnel accumulate": func(ctx context.Context) (result, error) {
			f, line := streampool.NewFunnel(factoryOf(func(context.Context, int) (streampool.FlushPlan, error) {
				return streampool.Discard(), boom
			}, nothing)), here()-2
			return result{line, true, true, true}, f.Partition(part.Value("p")).Submit(ctx, 1)
		},
		"funnel flush": func(ctx context.Context) (result, error) {
			f, line := streampool.NewMultiFunnel(factoryOf(func(context.Context, int) (streampool.FlushPlan, error) {
				return streampool.FlushAtClose(), nil
			}, func(context.Context) error { return boom })), here()-2
			return result{line, false, true, true}, f.Partition(part.Value("p")).Submit(ctx, 1)
		},
		"resequencer": func(ctx context.Context) (result, error) {
			r, line := streampool.NewFnResequencer(0,
				func(_ context.Context, _ streampool.Position, v int, _ error) error {
					if v == 1 {
						return boom
					}
					return nil
				}, streampool.MaxPending(5)), here()-6
			// The error is of the value that waits, and not of the one that releases it.
			return result{line, true, false, true}, errors.Join(
				r.Submit(ctx, 1, 1),
				streampool.WithFlow(ctx, func(ctx context.Context) error { return r.Submit(ctx, 0, 0) }, item.Value(-1)),
			)
		},
		"follow-up": func(ctx context.Context) (result, error) {
			task := streampool.NewTaskLauncher(nothing)
			return result{0, true, false, true}, streampool.WithFlow(ctx, task.Start,
				streampool.FlowFollowUpFn(func(context.Context) error { return boom }))
		},
	} {
		t.Run(name, func(t *testing.T) {
			require.NoError(t, runInScope(t, func(ctx context.Context) error {
				var want result
				require.NoError(t, streampool.WithFlow(ctx, func(ctx context.Context) (err error) {
					want, err = run(ctx)
					return err
				}, item.Value(7), tag.Infuse()))
				if name == "resequencer" {
					he := new(streampool.HandlerError)
					err := streampool.Drain(ctx) // tried again at the close
					require.ErrorAs(t, err, &he)
					v, ok := item.From(he.Flow)
					require.True(t, ok)
					require.Equal(t, -1, v, "the outer one is of the value that arrived")
					_, line := lineOf(he.OpPC)
					require.Equal(t, want.line, line)
					for errors.As(he.Err, &he) { //nolint:revive // to the innermost
					}
					checkHandlerError(t, he, boom, want.line)
					v, ok = item.From(he.Flow)
					require.True(t, ok)
					require.Equal(t, 7, v)
					for streampool.Drain(ctx) != nil { //nolint:revive // until it has no more
					}
					return nil
				}
				he := drainHandlerError(ctx, t)
				checkHandlerError(t, he, boom, want.line)
				v, ok := item.From(he.Flow)
				require.Equal(t, want.item, ok)
				if ok {
					require.Equal(t, 7, v)
				}
				_, ok = part.From(he.Flow)
				require.Equal(t, want.part, ok)
				require.Equal(t, want.tag, tag.InFlow(he.Flow))
				return nil
			}))
		})
	}
}

func checkHandlerError(t *testing.T, he *streampool.HandlerError, want error, line int) {
	t.Helper()
	require.ErrorIs(t, he, want)
	require.Equal(t, want, he.Err)
	require.Equal(t, want.Error(), he.Error())
	if line == 0 {
		require.Zero(t, he.OpPC)
		return
	}
	file, got := lineOf(he.OpPC)
	require.Equal(t, "handlererr_test.go", file)
	require.Equal(t, line, got)
}

// A HandlerError does not hold up the follow-ups of the flow, and its Flow is only for
// reading.
//
//nolint:contextcheck // as above
func TestHandlerError_FlowIsACopy(t *testing.T) {
	key := streampool.NewFlowKey[int]()
	ended := make(chan struct{})
	require.NoError(t, runInScope(t, func(ctx context.Context) error {
		w := streampool.NewWave(ctx)
		task := streampool.NewTaskLauncher(func(context.Context) error { return errors.New("boom") })
		require.NoError(t, streampool.WithFlow(ctx, task.Start,
			key.FollowUpFn(3, func(context.Context, int) error { close(ended); return nil })))
		var he *streampool.HandlerError
		for deadline := time.Now().Add(5 * time.Second); he == nil && time.Now().Before(deadline); {
			errors.As(streampool.TrySkimAll(ctx), &he)
		}
		require.NotNil(t, he)
		select {
		case <-ended:
		case <-time.After(5 * time.Second):
			require.Fail(t, "the follow-up did not run")
		}
		v, ok := key.From(he.Flow)
		require.True(t, ok)
		require.Equal(t, 3, v)
		require.ErrorContains(t, task.In(w).Start(he.Flow), "only for reading")
		return w.Drain(ctx)
	}))
}

// Without a flow there is nothing to see.
//
//nolint:contextcheck // as above
func TestHandlerError_NoFlow(t *testing.T) {
	key := streampool.NewFlowKey[int]()
	require.NoError(t, runInScope(t, func(ctx context.Context) error {
		require.NoError(t, streampool.NewTaskLauncher(func(context.Context) error { return errors.New("boom") }).Start(ctx))
		_, ok := key.From(drainHandlerError(ctx, t).Flow)
		require.False(t, ok)
		return nil
	}))
}

// An error of an inner scope has both ops.
func TestHandlerError_Nested(t *testing.T) {
	boom := errors.New("boom")
	require.NoError(t, runInScope(t, func(ctx context.Context) error {
		inner, innerLine := streampool.NewTaskLauncher(func(context.Context) error { return boom }), here()
		outer, outerLine := streampool.NewTaskLauncher(func(ctx context.Context) error {
			return streampool.Run(ctx, inner.Start)
		}), here()-2
		require.NoError(t, outer.Start(ctx))
		he := drainHandlerError(ctx, t)
		_, line := lineOf(he.OpPC)
		require.Equal(t, outerLine, line)
		require.ErrorIs(t, he, boom)
		var in *streampool.HandlerError
		require.ErrorAs(t, he.Err, &in)
		checkHandlerError(t, in, boom, innerLine)
		return nil
	}))
}

// The loop in the documentation: each value is accepted once, and each error of another
// value is seen once.
func TestHandlerError_SubmitAgain(t *testing.T) {
	const n = 200
	require.NoError(t, runInScope(t, func(ctx context.Context) error {
		bad := streampool.NewErrSkimmer(func(_ context.Context, err error) error { return err })
		got, reported := 0, 0
		sum := streampool.NewFnSkimmer(func(context.Context, int, error) error { got++; return nil })
		submit := func(v int) error {
			for {
				err := sum.Submit(ctx, v)
				var he *streampool.HandlerError
				if ctx.Err() != nil || !errors.As(err, &he) {
					return err
				}
				reported++
			}
		}
		fail := streampool.NewTaskLauncher(func(ctx context.Context) error { return bad.SubmitErr(ctx, errors.New("boom")) })
		started := 0
		for v := range n {
			for {
				err := fail.Start(ctx)
				if err == nil {
					started++
					break
				}
				reported++
			}
			require.NoError(t, submit(v))
		}
		for streampool.Drain(ctx) != nil {
			reported++
		}
		require.Equal(t, n, got)
		require.Equal(t, started, reported)
		return nil
	}))
}

// If the handler of a resequencer returns an error that is wrapped already, it stays the
// innermost one. The ops say which they are.
func TestHandlerError_WrappedInAResequencer(t *testing.T) {
	boom := errors.New("boom")
	key := streampool.NewFlowKey[int]()
	inner := streampool.NewTaskLauncher(func(context.Context) error { return boom })
	r := streampool.NewFnResequencer(0, func(ctx context.Context, _ streampool.Position, _ int, _ error) error {
		return streampool.Run(ctx, inner.Start)
	})
	var he *streampool.HandlerError
	require.ErrorAs(t, runInScope(t, func(ctx context.Context) error {
		return streampool.WithFlow(ctx, func(ctx context.Context) error { return r.Submit(ctx, 0, 0) }, key.Value(4))
	}), &he)
	require.Equal(t, r.PC(), he.OpPC)
	require.ErrorAs(t, he.Err, &he)
	require.Equal(t, inner.PC(), he.OpPC)
	require.Equal(t, boom, he.Err)
	v, _ := key.From(he.Flow) //nolint:contextcheck // as above
	require.Equal(t, 4, v)
}

func TestPC(t *testing.T) {
	handle := func(context.Context, int, error) error { return nil }
	discard := factoryOf(func(context.Context, int) (streampool.FlushPlan, error) {
		return streampool.Discard(), nil
	}, nothing)
	at := func(context.Context, streampool.Position, int, error) error { return nil }
	atRange := func(context.Context, streampool.Range, int, error) error { return nil }
	require.NoError(t, runInScope(t, func(ctx context.Context) error {
		w := streampool.NewWave(ctx)
		line := here()
		l := streampool.NewFnLauncher(handle)
		s := streampool.NewFnSkimmer(handle)
		f := streampool.NewFunnel(discard)
		m := streampool.NewMultiFunnel(discard)
		r := streampool.NewFnResequencer(0, at)
		rr := streampool.NewFnRangeResequencer(0, atRange)
		for i, pcs := range [][2]uintptr{
			{l.PC(), l.In(w).WithLimits(streampool.NewSemaphore(1)).PC()},
			{s.PC(), s.In(w).PC()},
			{f.PC(), f.In(w).Partition(streampool.NewFlowTag().Infuse()).PC()},
			{m.PC(), m.In(w).PC()},
			{r.PC(), r.In(w).PC()},
			{rr.PC(), rr.In(w).PC()},
		} {
			require.Equal(t, pcs[0], pcs[1])
			file, got := lineOf(pcs[0])
			require.Equal(t, "handlererr_test.go", file)
			require.Equal(t, line+1+i, got)
		}
		return nil
	}))
}

func TestPC_Regulator(t *testing.T) {
	reg, line := streampool.NewRegulator(), here()
	file, got := lineOf(reg.PC())
	require.Equal(t, "handlererr_test.go", file)
	require.Equal(t, line, got)
	op := streampool.NewTaskLauncher(nothing, streampool.RegulatedBy(reg))
	require.NotEqual(t, reg.PC(), op.PC(), "the op has the line that made it")
}
