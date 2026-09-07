// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package workq

import (
	"context"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/petenewcomb/streampool/internal/rdvq"
)

// blockingAddWork is a minimal [AddWorkFunc] for tests: it adds no work
// of its own and, on the blocking path, parks on the queue's waiters
// until notified or the context is cancelled.
func blockingAddWork(
	ctx context.Context,
	_ QueueWorkFunc[testWake],
	waiters *rdvq.Waiters[testWake],
	confirmWaitFn func() bool,
) (testWake, error) {
	if waiters == nil {
		// Non-blocking probe: no work to contribute.
		return testWake{}, nil
	}
	var err error
	var wake testWake
	waiters.WaitFunc(confirmWaitFn,
		func(waitCh <-chan testWake) bool {
			select {
			case n := <-waitCh:
				wake = n
				return true
			case <-ctx.Done():
				err = ctx.Err()
				return false
			}
		})
	return wake, err
}

// parkingAddWork is blockingAddWork with a park count: parks is bumped once
// the worker is registered and its confirm passed — a wake sent then lands
// on a parked worker whose confirm sweep is over.
type parkingAddWork struct {
	parks atomic.Int32
}

func (p *parkingAddWork) addWork(
	ctx context.Context,
	_ QueueWorkFunc[testWake],
	waiters *rdvq.Waiters[testWake],
	confirmWaitFn func() bool,
) (testWake, error) {
	if waiters == nil {
		return testWake{}, nil
	}
	var err error
	var wake testWake
	waiters.WaitFunc(confirmWaitFn,
		func(waitCh <-chan testWake) bool {
			p.parks.Add(1)
			select {
			case n := <-waitCh:
				wake = n
				return true
			case <-ctx.Done():
				err = ctx.Err()
				return false
			}
		})
	return wake, err
}

// deliverWhenParked waits for the worker's first park, marks src delivered,
// and lands one wake from src on it.
func deliverWhenParked(q *Accepted[testWake], p *parkingAddWork, src *countingSource, deadline time.Time) bool {
	for p.parks.Load() == 0 {
		if time.Now().After(deadline) {
			return false
		}
		runtime.Gosched()
	}
	src.delivered.Store(true)
	return q.waiters.Notify(testWake{src: src})
}

// deliverWake lands one source-carrying wake on the queue's waiter set,
// retrying until a parked worker takes it or the deadline passes (the
// caller's own assertions catch an undelivered wake). It probes with a nil
// miss handler — a dropped miss, not a persisted credit — because a credit
// would abort the worker's next park and keep the wake from ever landing.
func deliverWake(q *Accepted[testWake], src *countingSource, deadline time.Time) bool {
	for !q.waiters.Notify(testWake{src: src}) {
		if time.Now().After(deadline) {
			return false
		}
		runtime.Gosched()
	}
	return true
}

// TestController_ForwardsUnusedWakeBeforeRepark pins the controller's
// used-or-forwarded discipline (the eee5322 lineage): a relayed wake wakes
// the parked worker, whose retry sweep runs the postponed item; when nothing
// postponed starts, the held wake is forwarded to its source after the
// requeue, before the worker parks again — never dropped.
func TestController_ForwardsUnusedWakeBeforeRepark(t *testing.T) {
	q := Accepted[testWake]{}
	q.Init(nil)

	work := newWorkItem(func(ctx context.Context, ex Execution[testWake]) error {
		return nil // never Starting: always postpones
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	src := &countingSource{}
	deadline := time.Now().Add(4 * time.Second)
	go func() {
		deliverWake(&q, src, deadline)
		// The woken worker's sweep cannot start the item; the held wake
		// must come back to its source. Then let the worker exit.
		for src.forwards.Load() == 0 && time.Now().Before(deadline) {
			runtime.Gosched()
		}
		cancel()
	}()

	q.fresh.PushBack(work)
	_ = q.ExecuteOne(ctx, blockingAddWork, nil)

	if got := src.forwards.Load(); got != 1 {
		t.Fatalf("expected the unused wake to be forwarded exactly once, got %d", got)
	}
}

// announcedItem is a work item that a wake from src announces: it stands in
// for a gated work whose demand the wake names.
type announcedItem struct {
	workFuncItem
	src *countingSource
}

func newAnnouncedItem(src *countingSource, workFn WorkFunc[testWake]) *announcedItem {
	wi := &announcedItem{src: src}
	wi.Init(workFn)
	return wi
}

func (wi *announcedItem) AnnouncedBy(n testWake) bool { return n.src == wi.src }

// TestController_ConsumesWakeOnAnnouncedStart pins the consume arm: when the
// wake's retry sweep starts the work the wake announced, the wake was used
// productively and nothing is forwarded.
func TestController_ConsumesWakeOnAnnouncedStart(t *testing.T) {
	q := Accepted[testWake]{}
	q.Init(nil)

	src := &countingSource{}
	work := newAnnouncedItem(src, func(ctx context.Context, ex Execution[testWake]) error {
		if !src.delivered.Load() {
			return nil // postpones until the wake has landed
		}
		ex.Starting()
		return nil
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var p parkingAddWork
	go deliverWhenParked(&q, &p, src, time.Now().Add(4*time.Second))

	q.fresh.PushBack(work)
	err := q.ExecuteOne(ctx, p.addWork, nil)
	if err != nil {
		t.Fatalf("expected the postponed item to start, got err=%v", err)
	}
	if got := src.forwards.Load(); got != 0 {
		t.Fatalf("a consumed wake must not be forwarded, got %d forwards", got)
	}
}

// TestController_ForwardsWakeOnStrangerStart pins the stranger arm: the
// sweep the wake woke starts work the wake did not announce, so the wake is
// forwarded before that body runs — a body cannot capture a wake meant for
// someone else's attempt.
func TestController_ForwardsWakeOnStrangerStart(t *testing.T) {
	q := Accepted[testWake]{}
	q.Init(nil)

	src := &countingSource{}
	// Created first: the retry sweep attempts items in ID order, so the
	// stranger starts before the announced attempt could settle the wake.
	var forwardsAtStart int64 = -1
	stranger := newWorkItem(func(ctx context.Context, ex Execution[testWake]) error {
		if !src.delivered.Load() {
			return nil
		}
		ex.Starting()
		forwardsAtStart = src.forwards.Load()
		return nil
	})
	announced := newAnnouncedItem(src, func(ctx context.Context, ex Execution[testWake]) error {
		return nil // never starts
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var p parkingAddWork
	go deliverWhenParked(&q, &p, src, time.Now().Add(4*time.Second))

	q.fresh.PushBack(stranger)
	q.fresh.PushBack(announced)
	err := q.ExecuteOne(ctx, p.addWork, nil)
	if err != nil {
		t.Fatalf("expected the stranger to start, got err=%v", err)
	}
	if forwardsAtStart != 1 {
		t.Fatalf("expected the wake forwarded before the stranger's body ran, got %d forwards", forwardsAtStart)
	}
	if got := src.forwards.Load(); got != 1 {
		t.Fatalf("expected exactly one forward, got %d", got)
	}
}

// TestController_ForwardsWakeAtAnnouncedPostpone pins the settle at the
// announced attempt: when the work the wake announced runs and postpones,
// the wake is forwarded right there, before the sweep goes on — not held
// until the park.
func TestController_ForwardsWakeAtAnnouncedPostpone(t *testing.T) {
	q := Accepted[testWake]{}
	q.Init(nil)

	src := &countingSource{}
	announced := newAnnouncedItem(src, func(ctx context.Context, ex Execution[testWake]) error {
		return nil // always postpones
	})
	var forwardsSeen int64 = -1
	witness := newWorkItem(func(ctx context.Context, ex Execution[testWake]) error {
		if !src.delivered.Load() {
			return nil
		}
		// Attempted after the announced item in the woken sweep.
		forwardsSeen = src.forwards.Load()
		ex.Starting()
		return nil
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var p parkingAddWork
	go deliverWhenParked(&q, &p, src, time.Now().Add(4*time.Second))

	q.fresh.PushBack(announced)
	q.fresh.PushBack(witness)
	err := q.ExecuteOne(ctx, p.addWork, nil)
	if err != nil {
		t.Fatalf("expected the witness to start, got err=%v", err)
	}
	if forwardsSeen != 1 {
		t.Fatalf("expected the wake forwarded at the announced postpone, before the next attempt; saw %d forwards",
			forwardsSeen)
	}
	if got := src.forwards.Load(); got != 1 {
		t.Fatalf("expected exactly one forward, got %d", got)
	}
}

// TestController_ResweepsOnEventDuringSweep pins the event epoch. A sweep
// holds its items out of the postponed queue, so an event relayed during
// the sweep, after the item's attempt, reaches a party that cannot act on
// it: a peer parked ahead in the waiter queue, whose retry finds nothing.
// The sweeper must observe the event at park-commit and sweep again
// instead of parking. Here the peer parks first; the item's confirm-sweep
// attempt fires the event (delivered to the peer) and waits for the peer's
// fruitless retry to end back at a park; only a re-sweep can start it.
func TestController_ResweepsOnEventDuringSweep(t *testing.T) {
	q := Accepted[testWake]{}
	q.Init(nil)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	var peerParks atomic.Int32
	peerAddWork := func(
		ctx context.Context,
		queueFn QueueWorkFunc[testWake],
		waiters *rdvq.Waiters[testWake],
		confirmWaitFn func() bool,
	) (testWake, error) {
		if waiters == nil {
			return testWake{}, nil
		}
		var err error
		var wake testWake
		waiters.WaitFunc(confirmWaitFn,
			func(waitCh <-chan testWake) bool {
				peerParks.Add(1)
				select {
				case n := <-waitCh:
					wake = n
					return true
				case <-ctx.Done():
					err = ctx.Err()
					return false
				}
			})
		return wake, err
	}
	awaitPeerParks := func(n int32) {
		for peerParks.Load() < n && ctx.Err() == nil {
			runtime.Gosched()
		}
	}
	peerDone := make(chan struct{})
	go func() {
		defer close(peerDone)
		_ = q.ExecuteOne(ctx, peerAddWork, nil)
	}()

	tries := 0
	work := newWorkItem(func(ctx context.Context, ex Execution[testWake]) error {
		tries++
		switch tries {
		case 1:
			return nil
		case 2:
			// The event: its relay wakes the peer, whose retry finds
			// nothing (this item is in the sweeper's buffer) and re-parks.
			q.wakeOrSpawn(testWake{}) //nolint:contextcheck // the event, not a call chain
			awaitPeerParks(2)
			return nil
		default:
			ex.Starting()
			return nil
		}
	})

	awaitPeerParks(1) // the peer registers ahead of this worker
	q.fresh.PushBack(work)
	err := q.ExecuteOne(ctx, blockingAddWork, nil)
	cancel()
	<-peerDone
	if err != nil {
		t.Fatalf("expected the postponed item to start on the re-sweep, got err=%v", err)
	}
	if tries != 3 {
		t.Fatalf("expected exactly one re-sweep (3 attempts), got %d", tries)
	}
}

// TestWakeOrSpawn_WaveQueueMissKeepsNoCopy pins the conservation half of
// the offer-as-oracle rule: a conserved wake that misses on a queue that
// mints no workers dies with the false report — no held copy for a driver
// that is not bound to come; the source's verdict keeps the
// responsibility.
func TestWakeOrSpawn_WaveQueueMissKeepsNoCopy(t *testing.T) {
	q := Accepted[testWake]{}
	q.Init(nil)

	src := &countingSource{}
	if q.wakeOrSpawn(testWake{src: src}) {
		t.Fatal("a wave-queue miss must not report landed")
	}
	q.Reset()
	if got := src.forwards.Load(); got != 0 {
		t.Fatalf("a wave-queue miss must keep no copy; Reset forwarded %d", got)
	}
}
