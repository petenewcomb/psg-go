// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package workq

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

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
	wi.WorkItem.Init()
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
	q.Init(nil, nil)

	result, err := q.TryExecuteOne(context.Background(), nil)
	assert.False(t, result)
	assert.NoError(t, err)
}

// executeOne is one parking ExecuteOne on q, in a session of its own.
func executeOne[N Notification](
	ctx context.Context, q *Accepted[N], addWorkFn AddWorkFunc[N], onSecure Securer,
) error {
	var s Session[N]
	s.Begin(q)
	defer s.End()
	return s.ExecuteOne(ctx, addWorkFn, onSecure)
}

func TestAccepted_ExecuteOne_EndOfWork(t *testing.T) {
	q := Accepted[testWake]{}
	q.Init(nil, nil)

	// A nil AddWorkFunc: the drive ends where it would have parked.
	err := executeOne(context.Background(), &q, nil, nil)
	assert.Error(t, err)
	assert.ErrorIs(t, err, ErrEndOfWork)
}

func TestAccepted_TryExecuteOne_AcceptedWork(t *testing.T) {
	chk := require.New(t)
	q := Accepted[testWake]{}
	q.Init(nil, nil)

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
	q.Init(nil, nil)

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
	q.Init(nil, nil)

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
	q.Init(nil, nil)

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
	q.Init(nil, nil)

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
	chk.False(q.deliver(src.wake()), "a delivery with no driver parked is refused on a queue that mints no workers")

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
	q.Init(nil, nil)

	src := &countingSource{}
	tries := 0
	src.item = newWorkItem(func(ctx context.Context, ex Execution) error {
		tries++
		chk.True(ex.Delivered())
		return nil // declines again: back at the resource
	})
	chk.False(q.deliver(src.wake()))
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
	q.Init(spawner, nil)

	src := &countingSource{}
	src.item = newWorkItem(func(ctx context.Context, ex Execution) error {
		chk.True(ex.Delivered())
		ex.Starting()
		return nil
	})
	chk.True(q.deliver(src.wake()), "a spawned worker is bound to come: landed")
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
	q.Init(spawner, nil)

	src := &countingSource{}
	src.item = newWorkItem(func(ctx context.Context, ex Execution) error {
		chk.Zero(src.forwards.Load(), "the wake is settled after the attempt, not before")
		return nil
	})
	chk.True(q.deliver(src.wake()))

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
	q.Init(spawner, nil)

	src := &countingSource{}
	src.item = newWorkItem(func(ctx context.Context, ex Execution) error { return nil })
	chk.True(q.deliver(src.wake()))
	q.Reset()
	chk.Equal(int64(1), src.forwards.Load())
}

// deliverLateAddWork is an AddWorkFunc whose park delivers src's wake into its
// own registration and then ends without receiving it, reporting err: the
// wake reaches the worker late.
func deliverLateAddWork(
	chk *require.Assertions, q *Accepted[testWake], src *countingSource, err error,
) AddWorkFunc[testWake] {
	parks := 0
	return func(_ context.Context, _ <-chan testWake) (r AddWorkResult[testWake]) {
		parks++
		chk.Equal(1, parks, "the drive parks once")
		landed := q.deliver(src.wake()) //nolint:contextcheck // the event, not a call chain
		chk.True(landed, "the wake lands in the parked registration")
		if err != nil {
			r.Failed(err)
		}
		return r
	}
}

// TestAccepted_LateDeliveryIsAttempted pins the late arm of a park: a wake that
// reaches the worker as it withdraws is the drive's held notification, and the
// next pass attempts its item as a delivery; nothing is forwarded or kept.
// After ErrEndOfWork the drive's one more pass makes that attempt.
func TestAccepted_LateDeliveryIsAttempted(t *testing.T) {
	for _, parkErr := range []error{nil, ErrEndOfWork} {
		chk := require.New(t)
		q := Accepted[testWake]{}
		q.Init(nil, nil)
		src := &countingSource{}
		attempted := false
		src.item = newWorkItem(func(ctx context.Context, ex Execution) error {
			chk.True(ex.Delivered(), "the late wake's item is attempted as a delivery")
			attempted = true
			ex.Starting()
			return nil
		})
		chk.NoError(executeOne(context.Background(), &q, deliverLateAddWork(chk, &q, src, parkErr), nil))
		chk.True(attempted)
		chk.Zero(src.forwards.Load(), "the late wake is consumed by the start")
		chk.True(q.postponed.Empty())
	}
}

// TestAccepted_LateDeliveryOnLeavingIsKept pins the leaving arm with no other
// worker parked: a wake that reaches the worker late, as a park ends in an
// error that ends the drive with no further pass, is delivered again and kept
// as a miss is. On a queue that mints no workers the item is postponed and the
// wake forwarded; on a spawning queue the wake is held as counted demand and
// nothing is forwarded.
func TestAccepted_LateDeliveryOnLeavingIsKept(t *testing.T) {
	chk := require.New(t)
	errLeave := errors.New("leave")
	newItem := func() *workFuncItem {
		return newWorkItem(func(ctx context.Context, ex Execution) error {
			ex.Starting()
			return nil
		})
	}

	q := Accepted[testWake]{}
	q.Init(nil, nil)
	src := &countingSource{}
	src.item = newItem()
	chk.ErrorIs(executeOne(context.Background(), &q, deliverLateAddWork(chk, &q, src, errLeave), nil), errLeave)
	chk.False(q.postponed.Empty(), "the late item waits on the postponed queue")
	chk.Equal(int64(1), src.forwards.Load(), "the late wake goes back to its resource")
	result, err := q.TryExecuteOne(context.Background(), nil)
	chk.NoError(err)
	chk.True(result)

	sq := Accepted[testWake]{}
	spawner := &countingSpawner{}
	sq.Init(spawner, nil)
	src2 := &countingSource{}
	src2.item = newItem()
	chk.ErrorIs(executeOne(context.Background(), &sq, deliverLateAddWork(chk, &sq, src2, errLeave), nil), errLeave)
	chk.Equal(1, spawner.demand, "the late wake is held as counted demand")
	chk.Zero(src2.forwards.Load(), "a held wake is not forwarded")
	result, err = sq.TryExecuteOne(context.Background(), nil)
	chk.NoError(err)
	chk.True(result)
	chk.Zero(spawner.demand)
}

// TestAccepted_LateDeliveryOnLeavingReachesParkedWorker pins the leaving arm
// with another worker parked: the late wake is delivered again, to that
// worker, which attempts the item as a delivery; nothing is postponed or
// forwarded. A stash alone left the parked worker asleep beside the
// postponed item (plan 0x806896e774e5fea3, 2026-10-17).
func TestAccepted_LateDeliveryOnLeavingReachesParkedWorker(t *testing.T) {
	chk := require.New(t)
	errLeave := errors.New("leave")
	q := Accepted[testWake]{}
	q.Init(nil, nil)

	src := &countingSource{}
	var delivered atomic.Bool
	src.item = newWorkItem(func(ctx context.Context, ex Execution) error {
		delivered.Store(ex.Delivered())
		ex.Starting()
		return nil
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var other parkingAddWork
	otherDone := make(chan error, 1)
	// The leaving worker registers first, so the waiter set, which wakes
	// the longest-waiting worker, lands the delivery on it.
	leaving := func(_ context.Context, _ <-chan testWake) (r AddWorkResult[testWake]) {
		go func() { otherDone <- executeOne(ctx, &q, other.addWork, nil) }()
		for other.parks.Load() == 0 && ctx.Err() == nil {
			runtime.Gosched()
		}
		landed := q.deliver(src.wake()) //nolint:contextcheck // the event, not a call chain
		chk.True(landed, "the wake lands in the leaving worker's registration")
		r.Failed(errLeave)
		return r
	}
	chk.ErrorIs(executeOne(ctx, &q, leaving, nil), errLeave)
	chk.NoError(<-otherDone, "the parked worker takes the late wake and starts its item")
	chk.True(delivered.Load(), "the item is attempted as a delivery")
	chk.True(q.postponed.Empty(), "nothing is postponed")
	chk.Zero(src.forwards.Load(), "the wake is consumed by the start")
}

// A worker that leaves as it receives the wake for fresh work passes the wake
// to another parked worker, which runs the work.
func TestAccepted_FreshWakeOnLeavingReachesParkedWorker(t *testing.T) {
	chk := require.New(t)
	q := Accepted[testWake]{}
	q.Init(nil, nil)
	errLeaving := errors.New("leaving")

	parked := make(chan struct{}, 2)
	leaver := make(chan error, 1)
	go func() {
		leaver <- executeOne(context.Background(), &q, func(
			_ context.Context, ch <-chan testWake,
		) (r AddWorkResult[testWake]) {
			parked <- struct{}{}
			r.Notified(<-ch)
			r.Failed(errLeaving)
			return r
		}, nil)
	}()
	<-parked // the leaver waits first, so the wake is its

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stayer := make(chan error, 1)
	go func() {
		stayer <- executeOne(ctx, &q, func(ctx context.Context, ch <-chan testWake) (r AddWorkResult[testWake]) {
			parked <- struct{}{}
			select {
			case n := <-ch:
				r.Notified(n)
			case <-ctx.Done():
				r.Failed(ctx.Err())
			}
			return r
		}, nil)
	}()
	<-parked

	var ran atomic.Bool
	q.Accept(newWorkItem(func(_ context.Context, ex Execution) error {
		ex.Starting()
		ran.Store(true)
		return nil
	}))
	chk.ErrorIs(<-leaver, errLeaving)
	chk.NoError(<-stayer, "the parked worker was not woken for the work")
	chk.True(ran.Load())
}

// carryWake is a carry for the tests' queues.
func carryWake(w Work) testWake { return testWake{item: w} }

// TestAccepted_AcceptGivesOldestFreshItem pins the hand-over of a queue with a
// carry: the worker that Accept wakes receives the oldest fresh item with the
// wake, off the queue, and attempts it as fresh work.
func TestAccepted_AcceptGivesOldestFreshItem(t *testing.T) {
	chk := require.New(t)
	q := Accepted[testWake]{}
	q.Init(nil, carryWake)

	started := ""
	item := func(name string) *workFuncItem {
		return newWorkItem(func(ctx context.Context, ex Execution) error {
			chk.False(ex.Delivered(), "a given item is fresh work, not a delivery")
			ex.Starting()
			started = name
			return nil
		})
	}
	first, second := item("first"), item("second")
	err := executeOne(context.Background(), &q, func(_ context.Context, ch <-chan testWake) (r AddWorkResult[testWake]) {
		q.fresh.PushBack(first) // its wake is still to come
		q.Accept(second)
		n := <-ch
		chk.Same(first, n.Item())
		r.Notified(n)
		return r
	}, nil)
	chk.NoError(err)
	chk.Equal("first", started)
	chk.Equal(1, first.freed)
	chk.False(q.fresh.Empty(), "the second item waits for the next pass")
}

// TestAccepted_LeavingWorkerPassesGivenItemOn pins what becomes of an item that
// was given to a worker as it leaves: another parked worker gets it, or it goes
// back on the queue.
func TestAccepted_LeavingWorkerPassesGivenItemOn(t *testing.T) {
	leave := errors.New("leave")
	for _, otherParked := range []bool{false, true} {
		t.Run(fmt.Sprintf("otherParked=%v", otherParked), func(t *testing.T) {
			chk := require.New(t)
			q := Accepted[testWake]{}
			q.Init(nil, carryWake)
			work := newWorkItem(func(ctx context.Context, ex Execution) error {
				ex.Starting()
				return nil
			})
			other := make(chan error, 1)
			err := executeOne(context.Background(), &q, func(
				ctx context.Context, _ <-chan testWake,
			) (r AddWorkResult[testWake]) {
				q.Accept(work)
				if otherParked {
					parked := make(chan struct{})
					go func() {
						other <- executeOne(ctx, &q,
							func(_ context.Context, ch <-chan testWake) (r AddWorkResult[testWake]) {
								close(parked)
								r.Notified(<-ch)
								return r
							}, nil)
					}()
					<-parked
				}
				r.Failed(leave) // the item arrives late, as the worker withdraws
				return r
			}, nil)
			chk.ErrorIs(err, leave)
			if otherParked {
				chk.NoError(<-other)
				chk.True(q.fresh.Empty())
			} else {
				chk.Zero(work.freed)
				ok, err := q.TryExecuteOne(context.Background(), nil)
				chk.NoError(err)
				chk.True(ok)
			}
			chk.Equal(1, work.freed)
		})
	}
}

// TestAccepted_ReturnedItemKeepsItsPlace pins the order of fresh work with one
// worker at a time: an item given to the worker as it leaves is still attempted
// before the items accepted after it.
func TestAccepted_ReturnedItemKeepsItsPlace(t *testing.T) {
	chk := require.New(t)
	q := Accepted[testWake]{}
	q.Init(nil, carryWake)
	var got []int
	accept := func(i int) {
		q.Accept(newWorkItem(func(_ context.Context, ex Execution) error {
			ex.Starting()
			got = append(got, i)
			return nil
		}))
	}
	leave := errors.New("leave")
	for i := range 2 {
		err := executeOne(context.Background(), &q, func(
			context.Context, <-chan testWake,
		) (r AddWorkResult[testWake]) {
			accept(2 * i) // given to this worker, which leaves
			accept(2*i + 1)
			r.Failed(leave)
			return r
		}, nil)
		chk.ErrorIs(err, leave)
		for {
			ok, err := q.TryExecuteOne(context.Background(), nil)
			chk.NoError(err)
			if !ok {
				break
			}
		}
	}
	chk.Equal([]int{0, 1, 2, 3}, got)
}
