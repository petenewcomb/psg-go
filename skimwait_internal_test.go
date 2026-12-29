// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// While a pool's skim backlog is closed, a body with no value there does not
// wait, but its domain learns the backlog, which holds back the submits that
// start such bodies. A body with a value there waits until a pump takes it.
func TestSkimWait_OnlyForTheBodysOwnValue(t *testing.T) {
	require.NoError(t, WithPool(t.Context(), func(ctx context.Context) error {
		top, _ := metaFromContext(ctx)
		ps := top.wave.scope
		body := newSealedCtxMeta()
		defer unrefMeta(body)
		body.wave, body.reg, body.ctxType = top.wave, NewRegulator(), taskContext
		g := body.gate(NewRegulator(), (*skimPostWork)(nil))

		body.skims.pending.Add(1)
		require.False(t, g.holdsSkim(body), "the gate is open")
		ps.unskimmed.enter()
		ps.unskimmed.enter()
		body.skims.taken()
		require.False(t, g.holdsSkim(body), "the body has no value there")
		require.Same(t, &ps.unskimmed, body.reg.closedMember(ps, false, nil), "its domain learned the backlog")

		body.skims.pending.Add(1)
		lp := newLazyPark(body)
		defer lp.end(ctx)
		require.Equal(t, errExpired, g.waitTaken(ctx, body, lp, time.Now().Add(10*time.Millisecond)))
		done := make(chan error, 1)
		go func() { done <- g.waitTaken(ctx, body, lp, Forever) }()
		require.Eventually(t, func() bool { return !body.skims.waiters.Empty() }, 10*time.Second, time.Millisecond)
		body.skims.taken()
		select {
		case err := <-done:
			require.NoError(t, err)
		case <-time.After(10 * time.Second):
			t.Fatal("the body was not woken")
		}
		ps.unskimmed.leave()
		ps.unskimmed.leave()
		return nil
	}))
}

// Bodies that submit many values, from one goroutine and from several, all
// finish, and each value is handled once.
func TestSkimWait_ManyValuesPerBody(t *testing.T) {
	const bodies, values = 16, 500
	handled := 0
	require.NoError(t, WithPool(t.Context(), func(ctx context.Context) error {
		sk := NewFnSkimmer(func(context.Context, int, error) error { handled++; return nil })
		op := NewFnLauncher(func(ctx context.Context, _ int, _ error) error {
			errs := make(chan error, 2)
			for range 2 {
				go func() {
					for i := range values {
						if err := sk.Submit(ctx, i); err != nil {
							errs <- err
							return
						}
					}
					errs <- nil
				}()
			}
			err := <-errs
			if err2 := <-errs; err == nil {
				err = err2
			}
			return err
		})
		for i := range bodies {
			if err := op.Submit(ctx, i); err != nil {
				return err
			}
		}
		return nil
	}))
	require.Equal(t, 2*bodies*values, handled)
}

// The outer pool's only pump is the goroutine that waits for the inner pool, so
// a body of the inner pool must not wait until its values for the outer pool
// are taken.
func TestSkimWait_NotForValuesOfAnOuterPool(t *testing.T) {
	const values = 100
	handled := 0
	done := make(chan error, 1)
	go func() {
		done <- WithPool(t.Context(), func(outer context.Context) error {
			wave := NewWave(outer)
			defer wave.Close()
			up := NewFnSkimmer(func(context.Context, int, error) error { handled++; return nil }).In(wave)
			return WithPool(outer, func(inner context.Context) error {
				// Hold the inner pool's gate closed meanwhile.
				top, _ := metaFromContext(inner)
				b := &top.wave.scope.unskimmed
				ended := make(chan struct{})
				op := NewFnLauncher(func(ctx context.Context, _ int, _ error) error {
					defer close(ended)
					b.enter()
					b.enter()
					for i := range values {
						if err := up.Submit(ctx, i); err != nil {
							return err
						}
					}
					return nil
				})
				if err := op.Submit(inner, 0); err != nil {
					return err
				}
				select {
				case <-ended:
				case <-time.After(5 * time.Second):
					t.Error("the body waits for the outer pool's pump")
				}
				b.leave()
				b.leave()
				return nil
			})
		})
	}()
	require.NoError(t, <-done)
	require.Equal(t, values, handled)
}
