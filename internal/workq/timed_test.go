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

// scheduledWorkItem is a test [ScheduledWork] built on the embeddable
// [ScheduledWorkItem] base, adding only an Execute that records that it ran.
type scheduledWorkItem struct {
	ScheduledWorkItem
	runs atomic.Int32
	ran  chan struct{}
}

func newScheduledWorkItem() *scheduledWorkItem {
	wi := &scheduledWorkItem{ran: make(chan struct{})}
	wi.Init(NewGroupID())
	return wi
}

func (wi *scheduledWorkItem) Execute(_ context.Context, ex Execution[testWake]) error {
	if !ex.MayStart() {
		ex.Ready()
		return nil
	}
	ex.Starting()
	if wi.runs.Add(1) == 1 {
		close(wi.ran)
	}
	return nil
}

func awaitRun(ctx context.Context, t *testing.T, wi *scheduledWorkItem, what string) {
	t.Helper()
	select {
	case <-wi.ran:
	case <-ctx.Done():
		t.Fatalf("%s never ran", what)
	}
}

// A due deadline is honored by the scheduler's timer alone: no worker exists
// when the item is scheduled, so the timer's drain must accept the item and
// its push must spawn the worker that runs it.
func TestScheduler_Reschedule_DueRunsViaTimer(t *testing.T) {
	chk := require.New(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	s := NewScheduler[testWake]()
	s.Acquire()
	defer s.Wait()
	defer s.Release()

	w := newScheduledWorkItem()
	chk.True(s.Reschedule(w, time.Now().Add(-time.Millisecond)))
	awaitRun(ctx, t, w, "due scheduled work")
}

// ClaimForFlush takes a scheduled item out of the timer's hands: afterwards
// neither a Reschedule nor a second claim can see it as schedulable.
func TestScheduler_ClaimForFlush_RemovesScheduled(t *testing.T) {
	chk := require.New(t)

	s := NewScheduler[testWake]()
	s.Acquire()
	defer s.Wait()
	defer s.Release()

	w := newScheduledWorkItem()
	chk.True(s.Reschedule(w, time.Now().Add(time.Hour)))
	chk.True(s.ClaimForFlush(w), "the first claim wins the flush")
	chk.False(s.ClaimForFlush(w), "a claimed item cannot be claimed again")
	chk.False(s.Reschedule(w, time.Now()), "a claimed item cannot be rescheduled")
	chk.Zero(w.runs.Load(), "a claimed item is the claimant's to run, not the timer's")
}

// Rescheduling an item replaces its deadline in place: moved from far out to
// already due, it runs exactly once.
func TestScheduler_Reschedule_ReplacesInPlace(t *testing.T) {
	chk := require.New(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	s := NewScheduler[testWake]()
	s.Acquire()

	w := newScheduledWorkItem()
	chk.True(s.Reschedule(w, time.Now().Add(time.Hour)))
	chk.True(s.Reschedule(w, time.Now().Add(-time.Millisecond)))
	awaitRun(ctx, t, w, "rescheduled-to-due work")

	s.Release()
	s.Wait()
	chk.Equal(int32(1), w.runs.Load(), "the replaced deadline must not run the item twice")
}

// Future deadlines run at their deadline, not before, and the timer re-arms
// itself after a drain for the next one.
func TestScheduler_FutureDeadlines_RunInOrderAtDeadline(t *testing.T) {
	chk := require.New(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	s := NewScheduler[testWake]()
	s.Acquire()
	defer s.Wait()
	defer s.Release()

	const first, second = 30 * time.Millisecond, 60 * time.Millisecond
	start := time.Now()
	w1, w2 := newScheduledWorkItem(), newScheduledWorkItem()
	chk.True(s.Reschedule(w2, start.Add(second)))
	chk.True(s.Reschedule(w1, start.Add(first)))

	awaitRun(ctx, t, w1, "the first deadline's work")
	chk.GreaterOrEqual(time.Since(start), first, "ran before its deadline")
	chk.Zero(w2.runs.Load(), "the later deadline ran with the earlier one")

	awaitRun(ctx, t, w2, "the second deadline's work")
	chk.GreaterOrEqual(time.Since(start), second, "ran before its deadline")
}
