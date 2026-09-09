// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package workq

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestScheduler_Accept_ExecutesWork drives the whole intake path: Accept queues the
// work and, finding no parked worker, spawns a scheduler worker, which admits and
// executes it via ExecuteOne. No worker exists at the start, so this also exercises
// demand-driven spawn.
func TestScheduler_Accept_ExecutesWork(t *testing.T) {

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	s := NewScheduler[testWake]()
	s.Acquire()
	defer s.Wait() // join workers after Release
	defer s.Release()

	done := make(chan struct{})
	work := newWorkItem(func(_ context.Context, ex Execution[testWake]) error {
		ex.Starting()
		close(done)
		return nil
	})

	s.Accept(work)

	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("posted work was not executed")
	}
}

// scheduledFuncItem is a test [ScheduledWork] whose Execute runs a supplied
// WorkFunc, for scheduling flush-like work with test-controlled behavior.
type scheduledFuncItem struct {
	ScheduledWorkItem
	workFn WorkFunc[testWake]
}

func (wi *scheduledFuncItem) Execute(ctx context.Context, ex Execution[testWake]) error {
	return wi.workFn(ctx, ex)
}

// TestScheduler_DeadlineDuringBlockedAdmission pins the driver-arrival
// guarantee for scheduled work: a deadline that comes due while the pool's
// sole spin-up slot is held by a worker blocked inside an admission body must
// still produce a worker to run the due item. The blocked body here waits for
// the scheduled item's execution, so the test completes only if the
// deadline's wake reaches a worker that can serve it — the deadline fires
// with no worker parked, its miss handler asks the pool for a worker, and the
// slot-holder cannot help (it is pinned inside its body until the due item
// runs).
func TestScheduler_DeadlineDuringBlockedAdmission(t *testing.T) {
	chk := require.New(t)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	s := NewScheduler[testWake]()
	s.Acquire()
	defer s.Wait() // join workers after Release
	defer s.Release()

	entered := make(chan struct{})
	flushRan := make(chan struct{})
	giveUp := make(chan struct{})
	blockedDone := make(chan struct{})
	blocked := newWorkItem(func(_ context.Context, ex Execution[testWake]) error {
		ex.Starting()
		close(entered)
		select {
		case <-flushRan:
		case <-giveUp:
		}
		close(blockedDone)
		return nil
	})
	s.Accept(blocked)
	<-entered // the sole worker is now inside the body, its spin-up slot held

	flush := &scheduledFuncItem{}
	flush.Init(NewGroupID())
	flush.workFn = func(_ context.Context, ex Execution[testWake]) error {
		ex.Starting()
		close(flushRan)
		return nil
	}
	chk.True(s.Reschedule(flush, time.Now()))

	select {
	case <-blockedDone:
	case <-ctx.Done():
		// Unpin the worker so teardown's join can complete before failing.
		close(giveUp)
		t.Fatal("scheduled work never ran: the deadline's worker request was dropped while the slot-holder blocked in a body")
	}
}

// TestScheduler_Post_Multiple confirms several posted items all run (the worker loops
// Wait→Work over successive ExecuteOne calls, and demand spawns as needed).
func TestScheduler_Post_Multiple(t *testing.T) {

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	s := NewScheduler[testWake]()
	s.Acquire()
	defer s.Wait()
	defer s.Release()

	const n = 50
	var ran atomic.Int64
	allDone := make(chan struct{})
	for i := 0; i < n; i++ {
		work := newWorkItem(func(_ context.Context, ex Execution[testWake]) error {
			ex.Starting()
			if ran.Add(1) == n {
				close(allDone)
			}
			return nil
		})
		s.Accept(work)
	}

	select {
	case <-allDone:
	case <-ctx.Done():
		t.Fatalf("only %d of %d posted items ran", ran.Load(), n)
	}
}

// TestScheduler_PostponeRetriedBeforeFresh pins the Postpone door: work pushed
// as postponed from outside a drive is retried by a spawned worker ahead of
// any fresh work accepted before it. Red with Postpone pushing to fresh.
func TestScheduler_PostponeRetriedBeforeFresh(t *testing.T) {
	chk := require.New(t)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	s := NewScheduler[testWake]()
	// No worker yet: the two pushes below land before any pass runs, so the
	// pass order alone decides which starts first.
	var seq atomic.Int32
	var freshStarted, postponedStarted int32
	done := make(chan struct{})
	fresh := newWorkItem(func(_ context.Context, ex Execution[testWake]) error {
		freshStarted = seq.Add(1)
		ex.Starting()
		if seq.Load() == 2 {
			close(done)
		}
		return nil
	})
	postponed := newWorkItem(func(_ context.Context, ex Execution[testWake]) error {
		postponedStarted = seq.Add(1)
		ex.Starting()
		if seq.Load() == 2 {
			close(done)
		}
		return nil
	})
	s.accepted.fresh.PushBack(fresh) // accepted first, but without a wake: nothing runs yet
	s.Postpone(postponed)            // the wake that brings the worker up

	s.Acquire()
	defer s.Wait()
	defer s.Release()

	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("work was not executed")
	}
	chk.Equal(int32(1), postponedStarted, "the postponed item is retried first")
	chk.Equal(int32(2), freshStarted)
}
