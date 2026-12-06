// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestUnstarted_FirstHopHoldsTopLevel: concurrent top-level submits to an
// op behind a busy limiter leave a bounded backlog of its ops waiting to
// start (about two; the bound is soft); the rest wait at a gate (a top-level Start itself blocks until its task
// starts, so the backlog needs several submitters).
func TestUnstarted_FirstHopHoldsTopLevel(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	inPool(t, ctx, func(ctx context.Context) {
		wave := NewWave(ctx)
		r := NewRegulator()
		release := make(chan struct{})
		op := NewTaskLauncher(func(context.Context) error { <-release; return nil },
			RegulatedBy(r)).WithLimits(NewSemaphore(1)).In(wave)
		const submitters = 5
		done := make(chan error, submitters)
		for range submitters {
			go func() { done <- op.Start(ctx) }()
		}
		time.Sleep(settle)
		// The gate checks the count and the dispatch counts itself after: two
		// submitters that find the gates open in the same instant both count,
		// so the bound is soft (PN 2026-12-06). Some submitters are held.
		n := r.unstarted.Load()
		assert.True(t, n >= 1 && n < submitters-1, "one running, a bounded backlog, the rest held (got %d)", n)
		close(release)
		for range submitters {
			require.NoError(t, <-done)
		}
		require.NoError(t, wave.Drain(ctx))
		assert.Zero(t, r.unstarted.Load())
	})
}

// TestUnstarted_PropagatesUpstream: bodies of P that park submitting to a
// backlogged O teach P's domain O's count, so submits to P wait too.
func TestUnstarted_PropagatesUpstream(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	inPool(t, ctx, func(ctx context.Context) {
		wave := NewWave(ctx)
		rO, rP := NewRegulator(), NewRegulator()
		release := make(chan struct{})
		o := NewTaskLauncher(func(context.Context) error { <-release; return nil },
			RegulatedBy(rO)).WithLimits(NewSemaphore(1))
		p := NewTaskLauncher(func(ctx context.Context) error {
			for range 3 {
				if err := o.Start(ctx); err != nil {
					return err
				}
			}
			return nil
		}, RegulatedBy(rP)).In(wave)
		require.NoError(t, p.Start(ctx))
		require.Eventually(t, func() bool { return rP.has(rO) }, 5*time.Second, time.Millisecond,
			"the P body held at O's backlog teaches P's domain O's count")
		held := make(chan error, 1)
		go func() { held <- p.Start(ctx) }()
		select {
		case err := <-held:
			t.Fatalf("a submit to P went through while O is backlogged (err %v)", err)
		case <-time.After(settle):
		}
		close(release)
		require.NoError(t, <-held)
		require.NoError(t, wave.Drain(ctx))
	})
}

// TestUnstarted_RecursionDrains: an op whose bodies submit to itself at a
// one-permit limiter completes: its unstarted ops wait only on the permit,
// which its parked bodies give up.
func TestUnstarted_RecursionDrains(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	inPool(t, ctx, func(ctx context.Context) {
		wave := NewWave(ctx)
		var ran atomic.Int32
		var rec TaskLauncher
		depth := func(ctx context.Context) int { v, _ := ctx.Value(depthKey{}).(int); return v }
		rec = NewTaskLauncher(func(ctx context.Context) error {
			ran.Add(1)
			d := depth(ctx)
			if d >= 3 {
				return nil
			}
			for range 2 {
				if err := rec.Start(context.WithValue(ctx, depthKey{}, d+1)); err != nil {
					return err
				}
			}
			return nil
		}, RegulatedBy(NewRegulator())).WithLimits(NewSemaphore(1))
		require.NoError(t, rec.In(wave).Start(ctx))
		require.NoError(t, wave.Drain(ctx))
		assert.Equal(t, int32(15), ran.Load(), "a binary tree of depth 3")
	})
}

type depthKey struct{}

// TestSkimBacklog_BodyWaitsAndTeaches: a body's skim submits stop at the
// pool's skim backlog (above one, nobody pumping), and the body teaches its
// own domain the backlog, so a top-level submit to the body's op waits on
// it too; that submit helps, draining the backlog.
func TestSkimBacklog_BodyWaitsAndTeaches(t *testing.T) {
	var handled atomic.Int32
	sk := NewFnSkimmer(func(context.Context, int, error) error { handled.Add(1); return nil })
	bodyReg := NewRegulator()
	body := NewTaskLauncher(func(ctx context.Context) error {
		for i := range 4 {
			if err := sk.Submit(ctx, i); err != nil {
				return err
			}
		}
		return nil
	}, RegulatedBy(bodyReg))
	inPool(t, context.Background(), func(ctx context.Context) {
		w := NewWave(ctx)
		ps := waveImplOf(w).scope
		require.NoError(t, body.In(w).Start(ctx))
		require.Eventually(t, func() bool { return bodyReg.has(ps) }, 5*time.Second, time.Millisecond,
			"the body held at the skim backlog teaches its domain")
		assert.Equal(t, int32(2), ps.unskimmed.Load(), "two values queued; the body waits before the third")
		require.NoError(t, body.In(w).Start(ctx)) // helps: it drains the backlog first
		require.NoError(t, w.Drain(ctx))
	})
	assert.Equal(t, int32(8), handled.Load())
}

// TestSkimBacklog_PoolLocal: a domain that learned one pool's skim backlog
// does not wait on it from another pool.
func TestSkimBacklog_PoolLocal(t *testing.T) {
	r := NewRegulator()
	p1, p2 := newTestWaveImpl().scope, newTestWaveImpl().scope
	p1.unskimmed.Store(2)
	r.learn(p1)
	assert.Same(t, p1, r.saturatedMember(p1, false), "a party of p1 waits on it")
	assert.Nil(t, r.saturatedMember(p2, false), "a party of p2 does not")
	assert.True(t, r.has(p1), "still saturated: not pruned")
	p1.unskimmed.Store(0)
	assert.Nil(t, r.saturatedMember(p2, false))
	assert.False(t, r.has(p1), "pruned once unsaturated")
}
