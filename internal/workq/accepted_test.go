// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package workq

import (
	"context"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
)

type workFuncItem struct {
	WorkItem
	workFn WorkFunc[testWake]
}

// newWorkItem wraps workFn as a Work that honors the park's confirm the way a
// real work does: probed, it runs workFn up to its start point and reports
// Ready there instead of starting, so a test body's side effects past
// Starting (a channel close, a counter) run only in the sweep that starts it.
func newWorkItem(workFn WorkFunc[testWake]) *workFuncItem {
	wi := &workFuncItem{}
	wi.Init(probeAware(workFn))
	return wi
}

// probeAware adapts a test work function to the probe protocol: under a probe
// the function sees an Execution whose Starting reports Ready and unwinds the
// function right there (a sentinel panic, recovered here), so nothing past
// the start point runs before the sweep that actually starts it.
func probeAware(workFn WorkFunc[testWake]) WorkFunc[testWake] {
	return func(ctx context.Context, ex Execution[testWake]) (err error) {
		if ex.MayStart() {
			return workFn(ctx, ex)
		}
		defer func() {
			if r := recover(); r != nil {
				if r != probeStop {
					panic(r)
				}
				ex.Ready()
				err = nil
			}
		}()
		return workFn(ctx, probeExecution{ex})
	}
}

type probeStopSentinel struct{}

var probeStop = probeStopSentinel{}

// probeExecution is the Execution a probed test work sees: Starting unwinds to
// probeAware, which reports Ready.
type probeExecution struct{ Execution[testWake] }

func (probeExecution) Starting() { panic(probeStop) }

// newProbedWorkItem wraps workFn as a Work that sees every attempt, probes
// included; workFn must honor MayStart itself.
func newProbedWorkItem(workFn WorkFunc[testWake]) *workFuncItem {
	wi := &workFuncItem{}
	wi.Init(workFn)
	return wi
}

func (wi *workFuncItem) Init(workFn WorkFunc[testWake]) {
	wi.WorkItem.Init(NewGroupID())
	wi.workFn = workFn
}

func (wi *workFuncItem) Execute(ctx context.Context, ex Execution[testWake]) error {
	return wi.workFn(ctx, ex)
}

func TestAccepted_TryExecuteOne_NoWork(t *testing.T) {
	q := Accepted[testWake]{}
	q.Init(nil)

	result, err := q.TryExecuteOne(context.Background())
	assert.False(t, result)
	assert.NoError(t, err)
}

func TestAccepted_ExecuteOne_EndOfWork(t *testing.T) {
	q := Accepted[testWake]{}
	q.Init(nil)

	// A nil AddWorkFunc: the drive ends where it would have parked.
	err := q.ExecuteOne(context.Background(), nil, nil)
	assert.Error(t, err)
	assert.ErrorIs(t, err, ErrEndOfWork)
}

func TestAccepted_TryExecuteOne_AcceptedWork(t *testing.T) {
	q := Accepted[testWake]{}
	q.Init(nil)

	executed := false
	work := newWorkItem(func(ctx context.Context, ex Execution[testWake]) error {
		ex.Starting()
		executed = true
		return nil
	})
	q.Accept(work)

	result, _ := q.TryExecuteOne(context.Background())
	if !result {
		t.Error("Expected true when work was processed")
	}
	if !executed {
		t.Error("Expected work to be executed")
	}
}

func TestAccepted_ExecuteOne_AcceptedWork_Deferred(t *testing.T) {
	q := Accepted[testWake]{}
	q.Init(nil)

	tryCount := 0
	executed := false
	work := newWorkItem(func(ctx context.Context, ex Execution[testWake]) error {
		tryCount++
		if tryCount == 1 {
			// First try (non-blocking) - defer
			return nil
		}
		// Second try (with notification) - execute
		ex.Starting()
		executed = true
		return nil
	})

	q.Accept(work)

	_ = q.ExecuteOne(context.Background(), nil, nil) // retries the postponed work
	if !executed {
		t.Error("Expected work to be executed")
	}
	if tryCount != 2 {
		t.Errorf("Expected work to be tried twice, got %d", tryCount)
	}
}

func TestAccepted_TryExecuteOne_MultipleAccepted_OneSucceeds(t *testing.T) {
	q := Accepted[testWake]{}
	q.Init(nil)

	work1Executed := false
	work1 := newWorkItem(func(ctx context.Context, ex Execution[testWake]) error {
		return nil // Always not ready
	})

	work2Executed := false
	work2 := newWorkItem(func(ctx context.Context, ex Execution[testWake]) error {
		ex.Starting()
		work2Executed = true
		return nil // Always succeeds
	})

	work3Executed := false
	work3 := newWorkItem(func(ctx context.Context, ex Execution[testWake]) error {
		work3Executed = true
		return nil // Should not be executed due to early success
	})

	q.Accept(work1)
	q.Accept(work2)
	q.Accept(work3)

	result, _ := q.TryExecuteOne(context.Background())
	if !result {
		t.Error("Expected true when work was processed")
	}
	if work1Executed {
		t.Error("work1 should not have been executed (it was not ready)")
	}
	if !work2Executed {
		t.Error("work2 should have been executed")
	}
	if work3Executed {
		t.Error("work3 should not have been executed (early return)")
	}
}

// TestAccepted_TryExecuteOne_PostponedRetriedBeforeFresh pins the pass
// order against the idle gate: a fresh acceptance alone does not re-attempt
// a postponed item the queue has proven idle, and after an event the
// postponed item is retried before any fresh work starts.
func TestAccepted_TryExecuteOne_PostponedRetriedBeforeFresh(t *testing.T) {
	q := Accepted[testWake]{}
	q.Init(nil)

	postponedTries := 0
	postponedWork := newWorkItem(func(ctx context.Context, ex Execution[testWake]) error {
		postponedTries++
		// No call to ex.Starting(): postponed every time
		return nil
	})
	q.Accept(postponedWork)

	result1, _ := q.TryExecuteOne(context.Background())
	if result1 {
		t.Error("Expected false when work not ready")
	}

	// Fresh work with no event: the idle postponed item is skipped.
	newWorkExecuted := false
	newWork := newWorkItem(func(ctx context.Context, ex Execution[testWake]) error {
		if postponedTries != 1 {
			t.Errorf("Expected the idle postponed work skipped before the fresh start, tries=%d", postponedTries)
		}
		ex.Starting()
		newWorkExecuted = true
		return nil
	})
	q.Accept(newWork)

	result2, _ := q.TryExecuteOne(context.Background())
	if !result2 {
		t.Error("Expected true when new work was processed")
	}
	if !newWorkExecuted {
		t.Error("Expected new work to be executed")
	}

	// An event, then fresh work: the postponed item is retried before it
	// starts.
	q.relay(testWake{})
	newWork2Executed := false
	newWork2 := newWorkItem(func(ctx context.Context, ex Execution[testWake]) error {
		if postponedTries != 2 {
			t.Errorf("Expected the postponed work retried before the fresh start, tries=%d", postponedTries)
		}
		ex.Starting()
		newWork2Executed = true
		return nil
	})
	q.Accept(newWork2)

	result3, _ := q.TryExecuteOne(context.Background())
	if !result3 {
		t.Error("Expected true when new work was processed")
	}
	if !newWork2Executed {
		t.Error("Expected new work to be executed")
	}
}

// TestAccepted_TryExecuteOne_ProcessesPostponed pins the idle gate on the
// poll: a postponed item is not re-attempted until an event reaches the
// queue, and the pass after the event retries it.
func TestAccepted_TryExecuteOne_ProcessesPostponed(t *testing.T) {
	q := Accepted[testWake]{}
	q.Init(nil)

	deferredTryCount := 0
	deferredWork := newWorkItem(func(ctx context.Context, ex Execution[testWake]) error {
		deferredTryCount++
		if deferredTryCount == 1 {
			// First try does not call ex.Starting(), becomes postponed
			return nil
		}
		ex.Starting()
		return nil
	})
	q.Accept(deferredWork)

	result1, _ := q.TryExecuteOne(context.Background())
	if result1 {
		t.Error("Expected false when work not ready")
	}

	// No event: the postponed item is proven idle and skipped.
	result2, _ := q.TryExecuteOne(context.Background())
	if result2 {
		t.Error("Expected false with the postponed work idle")
	}
	if deferredTryCount != 1 {
		t.Errorf("Expected the idle postponed work skipped, tries=%d", deferredTryCount)
	}

	// An event: the next pass retries the postponed work.
	q.relay(testWake{})
	result3, _ := q.TryExecuteOne(context.Background())
	if !result3 {
		t.Error("Expected true when postponed work was processed")
	}
	if deferredTryCount != 2 {
		t.Errorf("Expected postponed work to be tried twice, got %d", deferredTryCount)
	}
}

// TestAccepted_ExecuteOne_ConfirmProbesThenSweepStarts pins the park's confirm as
// a probe: the sweep's attempt postpones the work; the confirm re-attempts it
// with MayStart false and the work reports Ready instead of starting; the
// confirm declines the park and the next sweep, with MayStart true, starts it.
// No attempt ever sees MayBlock true under a controller.
func TestAccepted_ExecuteOne_ConfirmProbesThenSweepStarts(t *testing.T) {
	q := Accepted[testWake]{}
	q.Init(nil)

	var mayStart []bool
	work := newProbedWorkItem(func(ctx context.Context, ex Execution[testWake]) error {
		if ex.MayBlock() {
			t.Error("a controller pass must never permit blocking")
		}
		mayStart = append(mayStart, ex.MayStart())
		switch len(mayStart) {
		case 1:
			return nil // the sweep: not ready, postponed
		case 2:
			ex.Ready() // the confirm: would start now
			return nil
		default:
			ex.Starting()
			return nil
		}
	})

	q.Accept(work)
	parks := 0
	addWorkFn := func(context.Context, <-chan testWake) (r AddWorkResult[testWake]) {
		parks++
		return r
	}

	if err := q.ExecuteOne(context.Background(), addWorkFn, nil); err != nil {
		t.Fatalf("ExecuteOne: %v", err)
	}
	if want := []bool{true, false, true}; !slices.Equal(mayStart, want) {
		t.Errorf("attempts saw MayStart %v, want %v (sweep, confirm, sweep)", mayStart, want)
	}
	if parks != 0 {
		t.Errorf("the confirm declined the park, but the worker parked %d times", parks)
	}
}
