// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"testing"
	"time"

	"github.com/petenewcomb/streampool/internal/permits"
	"github.com/stretchr/testify/require"
)

// A top-level submit waits at an unsaturated backlog while a body is parked
// there; a body's submit does not. When the body leaves without the turn,
// nothing else looks for a waiter, so its unpark must wake the submit.
func TestBacklog_ParkedBodyHoldsTopLevelSubmits(t *testing.T) {
	r := NewRegulator()
	b := &NewRegulator().permitWaiting
	r.learn(b)
	b.park()
	require.Same(t, b, r.closed(nil, false, true, false, nil), "a top-level submit waits")
	require.Nil(t, r.closed(nil, false, false, false, nil), "a body passes")
	require.Same(t, b, r.closed(nil, false, true, false, nil), "the look of a body does not unlearn the member")

	waiting, woken := make(chan struct{}), make(chan bool, 1)
	go func() {
		_, turn := b.WaitFunc(b.shouldWait, func(ch <-chan permits.Wake) (permits.Wake, bool) {
			close(waiting)
			select {
			case w := <-ch:
				return w, true
			case <-time.After(10 * time.Second):
				return permits.Wake{}, false
			}
		})
		woken <- turn
	}()
	<-waiting
	b.unpark(false)
	require.True(t, <-woken, "the submit is woken when the body leaves")
	b.endTurn()
	require.Nil(t, r.closed(nil, false, true, false, nil), "nothing is parked")
}

// Bodies that wait for the instance of a [NewFunnel] hold back the top level and, if there
// is more than one, other bodies too, but no submit that the instance may wait for.
func TestIntake_BodiesWaitForAnInstance(t *testing.T) {
	r, own := NewRegulator(), NewRegulator()
	at := &r.instanceWaiting
	own.learn(at)
	check := func(topLevel, body *backlog) {
		t.Helper()
		for _, reg := range []*Regulator{r, own} {
			require.Same(t, topLevel, reg.closed(nil, false, true, false, nil))
			require.Same(t, body, reg.closed(nil, false, false, false, nil))
			require.Nil(t, reg.closed(nil, false, true, true, nil))
			require.Nil(t, reg.closed(nil, false, false, true, nil))
		}
	}
	for _, body := range []*backlog{nil, at} {
		at.enter()
		at.park()
		check(at, body)
	}
	for _, topLevel := range []*backlog{at, nil} {
		at.unpark(false)
		at.leave()
		check(topLevel, nil)
	}
}

// A submit is needed if it comes from an accumulate, a flush or a skim handler, or from a
// scope that one of them waits for, at any distance.
func TestCtxMeta_Needed(t *testing.T) {
	needed := func(ctx context.Context) bool {
		m, ok := metaFromContext(ctx)
		require.True(t, ok)
		return m.needed()
	}
	inTask := func(ctx context.Context, fn func(ctx context.Context)) {
		inScope(t, ctx, func(ctx context.Context) {
			require.NoError(t, NewTaskLauncher(func(ctx context.Context) error { fn(ctx); return nil }).Start(ctx))
		})
	}
	check := func(want bool) func(ctx context.Context) {
		return func(ctx context.Context) {
			inScope(t, ctx, func(ctx context.Context) { require.Equal(t, want, needed(ctx)) })
			inTask(ctx, func(ctx context.Context) {
				require.Equal(t, want, needed(ctx))
				inScope(t, ctx, func(ctx context.Context) { require.Equal(t, want, needed(ctx)) })
			})
		}
	}
	check(false)(context.Background())
	inTask(context.Background(), check(false))
	inScope(t, context.Background(), func(ctx context.Context) {
		waits := func(ctx context.Context) {
			require.True(t, needed(ctx))
			check(true)(ctx)
		}
		f := NewFunnel(NewAccumulatorFactory(func() Accumulator[int] {
			return NewAccumulator(func(ctx context.Context, _ int, _ error) (FlushPlan, error) {
				waits(ctx)
				return FlushAtClose(), nil
			}, func(ctx context.Context) error { waits(ctx); return nil })
		}))
		require.NoError(t, f.Submit(ctx, 1))
		require.NoError(t, NewFnSkimmer(func(ctx context.Context, _ int, _ error) error {
			waits(ctx)
			return nil
		}).Submit(ctx, 1))
		// A task that an accumulate starts in its own scope is waited for by nobody.
		require.NoError(t, NewFunnel(NewAccumulatorFactory(func() Accumulator[int] {
			return NewAccumulator(func(ctx context.Context, _ int, _ error) (FlushPlan, error) {
				return FlushAtClose(), NewTaskLauncher(func(ctx context.Context) error {
					require.False(t, needed(ctx))
					return nil
				}).Start(ctx)
			}, func(context.Context) error { return nil })
		})).Submit(ctx, 1))
	})
}
