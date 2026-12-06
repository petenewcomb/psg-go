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

// capturedUpward runs the shape that replaces an upward submit at pool scope
// (WORKING_NOTES 12-06, option A): an outer skim handler, holding a permit of
// its skimmer's limiter, drives a sub-wave; the sub-wave's own skim handler,
// on the same goroutine, submits a task into the outer wave through the
// OUTER handler's ctx, captured in a closure. target is the outer-wave op.
func capturedUpward(t *testing.T, target *TaskLauncher, afterInner func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	outerWave := NewWave()
	outer := NewFnSkimmer(func(outerCtx context.Context, _ int, _ error) error {
		sub := NewWave()
		inner := NewFnSkimmer(func(context.Context, int, error) error {
			// The captured outer ctx: a handler submit into its own wave.
			return target.In(outerWave).Start(outerCtx)
		}).In(sub)
		producer := NewTaskLauncher(func(ctx context.Context) error {
			return inner.Submit(ctx, 1)
		})
		if err := producer.In(sub).Start(outerCtx); err != nil {
			return err
		}
		err := sub.CloseAndSkimAll(outerCtx)
		if afterInner != nil {
			afterInner()
		}
		return err
	}).WithLimits(NewSemaphore(1)).In(outerWave)
	require.NoError(t, outer.Submit(ctx, 1))
	require.NoError(t, outerWave.CloseAndSkimAll(ctx))
}

func TestCapturedUpward_GateOpen(t *testing.T) {
	var ran atomic.Int32
	target := NewTaskLauncher(func(context.Context) error { ran.Add(1); return nil })
	capturedUpward(t, &target, nil)
	assert.Equal(t, int32(1), ran.Load())
}

// TestCapturedUpward_GateClosed: with the target's gate closed the submit
// rests (the outer handler is the outer wave's pump), the inner drain and
// the outer handler return, and the item runs once the gate opens.
func TestCapturedUpward_GateClosed(t *testing.T) {
	r, g := closedRegulator()
	var ran atomic.Int32
	target := NewTaskLauncher(func(context.Context) error { ran.Add(1); return nil }, RegulatedBy(r))
	opened := false
	capturedUpward(t, &target, func() {
		assert.Zero(t, ran.Load(), "the rested item waits for the gate")
		g.open()
		opened = true
	})
	assert.True(t, opened)
	assert.Equal(t, int32(1), ran.Load())
}
