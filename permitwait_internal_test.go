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

// TestPermitWait_FirstHopHoldsTopLevel: of top-level submits that arrive one
// after another at an op behind a busy limiter, two wait for a permit and
// the rest are held at the gate. (A top-level Start blocks until its task
// starts, so the backlog needs several submitters. Submitters that arrive in
// the same instant can all pass the gate: the bound is soft, one op per
// submitting goroutine.)
func TestPermitWait_FirstHopHoldsTopLevel(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	inScope(t, ctx, func(ctx context.Context) {
		wave := NewWave(ctx)
		r := NewRegulator()
		release := make(chan struct{})
		op := NewTaskLauncher(func(context.Context) error { <-release; return nil },
			RegulatedBy(r)).WithLimits(NewSemaphore(1)).In(wave)
		const submitters = 5
		done := make(chan error, submitters)
		for range submitters {
			go func() { done <- op.Start(ctx) }()
			time.Sleep(settle)
		}
		assert.Equal(t, int32(2), r.permitWaiting.count.Load(), "one running, two waiting, the rest held")
		close(release)
		for range submitters {
			require.NoError(t, <-done)
		}
		require.NoError(t, wave.Drain(ctx))
		assert.Zero(t, r.permitWaiting.count.Load())
	})
}

// TestPermitWait_PropagatesUpstream: bodies of P that park submitting to a
// backlogged O teach P's domain O's count, so submits to P wait too.
func TestPermitWait_PropagatesUpstream(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	inScope(t, ctx, func(ctx context.Context) {
		wave := NewWave(ctx)
		rO, rP := NewRegulator(), NewRegulator()
		release := make(chan struct{})
		o := NewTaskLauncher(func(context.Context) error { <-release; return nil },
			RegulatedBy(rO)).WithLimits(NewSemaphore(1))
		p := NewTaskLauncher(func(ctx context.Context) error {
			for range 3 { // the first body's second op and the second body's first wait
				if err := o.Start(ctx); err != nil {
					return err
				}
			}
			return nil
		}, RegulatedBy(rP)).In(wave)
		require.NoError(t, p.Start(ctx))
		require.NoError(t, p.Start(ctx))
		require.Eventually(t, func() bool {
			return rO.permitWaiting.saturated() && rP.has(&rO.permitWaiting)
		}, 5*time.Second, time.Millisecond,
			"the P bodies that wait for O's permit teach P's domain O's count")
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

// TestPermitWait_RecursionDrains: an op whose bodies submit to itself at a
// one-permit limiter completes: its waiting ops wait only on the permit,
// which its parked bodies give up.
func TestPermitWait_RecursionDrains(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	inScope(t, ctx, func(ctx context.Context) {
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

// TestPermitWait_ExecutorWaitIsNotBacklog: ops with no limiter never count,
// so many start at once and their gate never closes.
func TestPermitWait_ExecutorWaitIsNotBacklog(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	inScope(t, ctx, func(ctx context.Context) {
		r := NewRegulator()
		var peak atomic.Int32
		op := NewTaskLauncher(func(context.Context) error { return nil }, RegulatedBy(r))
		fan := NewTaskLauncher(func(ctx context.Context) error {
			for range 1000 {
				if err := op.Start(ctx); err != nil {
					return err
				}
				peak.Store(max(peak.Load(), r.permitWaiting.count.Load()))
			}
			return nil
		})
		require.NoError(t, fan.Start(ctx))
		require.NoError(t, Drain(ctx))
		assert.Zero(t, peak.Load())
	})
}

type depthKey struct{}

// TestSkimBacklog_BodyWaitsAndTeaches: a body's skim submits stop at the
// scope's skim backlog (above one, nobody pumping), and the body teaches its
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
	inScope(t, context.Background(), func(ctx context.Context) {
		w := NewWave(ctx)
		rs := waveImplOf(w).scope
		require.NoError(t, body.In(w).Start(ctx))
		require.Eventually(t, func() bool { return bodyReg.has(&rs.unskimmed) }, 5*time.Second, time.Millisecond,
			"the body held at the skim backlog teaches its domain")
		assert.Equal(t, int32(2), rs.unskimmed.count.Load(), "two values queued; the body waits before the third")
		require.NoError(t, body.In(w).Start(ctx)) // helps: it drains the backlog first
		require.NoError(t, w.Drain(ctx))
	})
	assert.Equal(t, int32(8), handled.Load())
}

// TestSkimBacklog_ScopeLocal: a domain that learned one scope's skim backlog
// does not wait on it from another scope.
func TestSkimBacklog_ScopeLocal(t *testing.T) {
	r := NewRegulator()
	p1, p2 := newTestWaveImpl().scope, newTestWaveImpl().scope
	p1.unskimmed.count.Store(2)
	r.learn(&p1.unskimmed)
	assert.Same(t, &p1.unskimmed, r.closedMember(p1, false, nil), "a party of p1 waits on it")
	assert.Nil(t, r.closedMember(p2, false, nil), "a party of p2 does not")
	assert.True(t, r.has(&p1.unskimmed), "still saturated: not pruned")
	p1.unskimmed.count.Store(0)
	assert.Nil(t, r.closedMember(p2, false, nil))
	assert.False(t, r.has(&p1.unskimmed), "pruned once unsaturated")
}
