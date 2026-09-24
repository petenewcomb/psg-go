// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package workq

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type workFuncItem struct {
	WorkItem
	workFn WorkFunc
	freed  int
}

func newWorkItem(workFn WorkFunc) *workFuncItem {
	wi := &workFuncItem{}
	wi.Init(workFn)
	return wi
}

func (wi *workFuncItem) Init(workFn WorkFunc) {
	wi.WorkItem.Init(NewGroupID())
	wi.workFn = workFn
}

func (wi *workFuncItem) Execute(ctx context.Context, ex Execution) error {
	return wi.workFn(ctx, ex)
}

func (wi *workFuncItem) Free() { wi.freed++ }

// countingSpawner stands in for a worker pool: it counts the unmet demand
// the queue registers.
type countingSpawner struct{ demand int }

func (s *countingSpawner) RegisterUnmetDemand()   { s.demand++ }
func (s *countingSpawner) UnregisterUnmetDemand() { s.demand-- }

func TestAccepted_TryExecuteOne_NoWork(t *testing.T) {
	q := Accepted[testWake]{}
	q.Init(nil)

	result, err := q.TryExecuteOne(context.Background(), nil)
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
	chk := require.New(t)
	q := Accepted[testWake]{}
	q.Init(nil)

	executed := false
	work := newWorkItem(func(ctx context.Context, ex Execution) error {
		chk.False(ex.Delivered(), "fresh work is not a delivery")
		ex.Starting()
		executed = true
		return nil
	})
	q.Accept(work)

	result, err := q.TryExecuteOne(context.Background(), nil)
	chk.NoError(err)
	chk.True(result)
	chk.True(executed)
	chk.Equal(1, work.freed, "a started work is freed by the controller")
}

// TestAccepted_DeclinedWorkRestsAtItsResource pins the engine's loss of the
// state "an item nobody is attempting": a work that declines is not
// re-attempted by the queue — it rests at the resource that refused it,
// which delivers it — and is not freed.
func TestAccepted_DeclinedWorkRestsAtItsResource(t *testing.T) {
	chk := require.New(t)
	q := Accepted[testWake]{}
	q.Init(nil)

	tries := 0
	work := newWorkItem(func(ctx context.Context, ex Execution) error {
		tries++
		return nil // declines: registered elsewhere
	})
	q.Accept(work)

	result, err := q.TryExecuteOne(context.Background(), nil)
	chk.NoError(err)
	chk.False(result)
	result, err = q.TryExecuteOne(context.Background(), nil)
	chk.NoError(err)
	chk.False(result)
	chk.Equal(1, tries, "the queue does not retry a declined work")
	chk.Zero(work.freed, "a declined work is the resource's, not freed")
}

func TestAccepted_TryExecuteOne_MultipleAccepted_OneSucceeds(t *testing.T) {
	chk := require.New(t)
	q := Accepted[testWake]{}
	q.Init(nil)

	work1Executed := false
	work1 := newWorkItem(func(ctx context.Context, ex Execution) error {
		work1Executed = true
		return nil // declines
	})
	work2Executed := false
	work2 := newWorkItem(func(ctx context.Context, ex Execution) error {
		ex.Starting()
		work2Executed = true
		return nil
	})
	work3Executed := false
	work3 := newWorkItem(func(ctx context.Context, ex Execution) error {
		work3Executed = true
		return nil
	})

	q.Accept(work1)
	q.Accept(work2)
	q.Accept(work3)

	result, err := q.TryExecuteOne(context.Background(), nil)
	chk.NoError(err)
	chk.True(result)
	chk.True(work1Executed, "fresh work is attempted in FIFO order")
	chk.True(work2Executed)
	chk.False(work3Executed, "the pass ends at the first start")
}

// TestAccepted_ErroredAttemptFreesWork pins the errored attempt: the work
// is freed by the controller and the error is the drive's result.
func TestAccepted_ErroredAttemptFreesWork(t *testing.T) {
	chk := require.New(t)
	q := Accepted[testWake]{}
	q.Init(nil)

	errRefused := errors.New("refused")
	work := newWorkItem(func(ctx context.Context, ex Execution) error {
		return errRefused
	})
	q.Accept(work)

	result, err := q.TryExecuteOne(context.Background(), nil)
	chk.ErrorIs(err, errRefused)
	chk.False(result)
	chk.Equal(1, work.freed)
}

// TestAccepted_DeliveredWorkAttemptedBeforeFresh pins the pass order: an
// item a resource delivered is attempted before any fresh work, and its
// attempt is a delivery.
func TestAccepted_DeliveredWorkAttemptedBeforeFresh(t *testing.T) {
	chk := require.New(t)
	q := Accepted[testWake]{}
	q.Init(nil)

	freshExecuted := false
	fresh := newWorkItem(func(ctx context.Context, ex Execution) error {
		freshExecuted = true
		ex.Starting()
		return nil
	})
	q.Accept(fresh)

	src := &countingSource{}
	deliveredExecuted := false
	src.item = newWorkItem(func(ctx context.Context, ex Execution) error {
		chk.True(ex.Delivered(), "the carried item's attempt is a delivery")
		chk.False(freshExecuted, "the delivered item is attempted before fresh work")
		deliveredExecuted = true
		ex.Starting()
		return nil
	})
	chk.False(q.relay(src.wake()), "a delivery with no driver parked is refused on a queue that mints no workers")

	result, err := q.TryExecuteOne(context.Background(), nil)
	chk.NoError(err)
	chk.True(result)
	chk.True(deliveredExecuted)
	chk.False(freshExecuted)
	chk.Zero(src.forwards.Load(), "the refused wake died with the report; nothing to forward")
}

// TestAccepted_RefusedDeliveryPostponesItem pins the queue that mints no
// workers: a refused delivery leaves the bare item on the postponed queue,
// owed exactly one attempt, and the wake dies with the false report.
func TestAccepted_RefusedDeliveryPostponesItem(t *testing.T) {
	chk := require.New(t)
	q := Accepted[testWake]{}
	q.Init(nil)

	src := &countingSource{}
	tries := 0
	src.item = newWorkItem(func(ctx context.Context, ex Execution) error {
		tries++
		chk.True(ex.Delivered())
		return nil // declines again: back at the resource
	})
	chk.False(q.relay(src.wake()))
	chk.False(q.postponed.Empty(), "the item waits on the postponed queue")

	result, err := q.TryExecuteOne(context.Background(), nil)
	chk.NoError(err)
	chk.False(result)
	chk.True(q.postponed.Empty(), "one attempt, then the item is the resource's")
	result, err = q.TryExecuteOne(context.Background(), nil)
	chk.NoError(err)
	chk.False(result)
	chk.Equal(1, tries)
	chk.Zero(src.forwards.Load(), "no wake was held for a refused delivery")
}

// TestAccepted_MissedDeliveryOnSpawningQueueIsHeldAsDemand pins the
// spawn-capable queue: a delivery no worker took is held with its wake as
// counted unmet demand — landed, a worker is bound to come — and the pass
// that takes it unregisters the demand and attempts the item as a
// delivery, consuming the wake on a start.
func TestAccepted_MissedDeliveryOnSpawningQueueIsHeldAsDemand(t *testing.T) {
	chk := require.New(t)
	q := Accepted[testWake]{}
	spawner := &countingSpawner{}
	q.Init(spawner)

	src := &countingSource{}
	src.item = newWorkItem(func(ctx context.Context, ex Execution) error {
		chk.True(ex.Delivered())
		ex.Starting()
		return nil
	})
	chk.True(q.relay(src.wake()), "a spawned worker is bound to come: landed")
	chk.Equal(1, spawner.demand, "the held wake is counted demand")
	chk.True(q.postponed.Empty(), "a spawning queue postpones nothing")

	result, err := q.TryExecuteOne(context.Background(), nil)
	chk.NoError(err)
	chk.True(result)
	chk.Zero(spawner.demand, "the worker that took the wake met the demand")
	chk.Zero(src.forwards.Load(), "a consumed wake is not forwarded")
}

// TestAccepted_HeldWakeForwardedOnDeliveredDecline pins the settle of a
// held wake whose item declines again: forwarded once, after the attempt.
func TestAccepted_HeldWakeForwardedOnDeliveredDecline(t *testing.T) {
	chk := require.New(t)
	q := Accepted[testWake]{}
	spawner := &countingSpawner{}
	q.Init(spawner)

	src := &countingSource{}
	src.item = newWorkItem(func(ctx context.Context, ex Execution) error {
		chk.Zero(src.forwards.Load(), "the wake is settled after the attempt, not before")
		return nil
	})
	chk.True(q.relay(src.wake()))

	result, err := q.TryExecuteOne(context.Background(), nil)
	chk.NoError(err)
	chk.False(result)
	chk.Equal(int64(1), src.forwards.Load())
	chk.Zero(spawner.demand)
}

// TestAccepted_ResetForwardsHeldWakes pins the queue's teardown: wakes held
// for a worker that never came go back to their sources.
func TestAccepted_ResetForwardsHeldWakes(t *testing.T) {
	chk := require.New(t)
	q := Accepted[testWake]{}
	spawner := &countingSpawner{}
	q.Init(spawner)

	src := &countingSource{}
	src.item = newWorkItem(func(ctx context.Context, ex Execution) error { return nil })
	chk.True(q.relay(src.wake()))
	q.Reset()
	chk.Equal(int64(1), src.forwards.Load())
}

// TestAccepted_OrphanedDeliveryIsStashed pins the orphan handler: a delivery
// that landed in a registration its worker abandoned is kept as a miss is.
// On a queue that mints no workers the item is postponed and the wake
// forwarded (the rank declines); on a spawning queue the wake is held as
// counted demand and nothing is forwarded.
func TestAccepted_OrphanedDeliveryIsStashed(t *testing.T) {
	chk := require.New(t)

	q := Accepted[testWake]{}
	q.Init(nil)
	src := &countingSource{}
	src.item = newWorkItem(func(ctx context.Context, ex Execution) error {
		ex.Starting()
		return nil
	})
	q.orphaned(src.wake())
	chk.False(q.postponed.Empty(), "the orphaned item waits on the postponed queue")
	chk.Equal(int64(1), src.forwards.Load(), "the orphaned wake is forwarded: the rank declines")
	result, err := q.TryExecuteOne(context.Background(), nil)
	chk.NoError(err)
	chk.True(result)

	sq := Accepted[testWake]{}
	spawner := &countingSpawner{}
	sq.Init(spawner)
	src2 := &countingSource{}
	src2.item = newWorkItem(func(ctx context.Context, ex Execution) error {
		ex.Starting()
		return nil
	})
	sq.orphaned(src2.wake())
	chk.Equal(1, spawner.demand, "the orphaned wake is held as counted demand")
	chk.Zero(src2.forwards.Load(), "a held wake is not forwarded")
	result, err = sq.TryExecuteOne(context.Background(), nil)
	chk.NoError(err)
	chk.True(result)
	chk.Zero(spawner.demand)
}
