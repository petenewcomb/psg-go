// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package workq

import (
	"context"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

// blockingAddWork is the simplest park: it selects on the notification
// channel and the context.
func blockingAddWork(ctx context.Context, waitCh <-chan testWake) (r AddWorkResult[testWake]) {
	select {
	case n := <-waitCh:
		r.Notified(n)
	case <-ctx.Done():
		r.Failed(ctx.Err())
	}
	return r
}

// parkingAddWork counts the parks of the worker it serves.
type parkingAddWork struct {
	parks atomic.Int32
}

func (p *parkingAddWork) addWork(ctx context.Context, waitCh <-chan testWake) AddWorkResult[testWake] {
	p.parks.Add(1)
	return blockingAddWork(ctx, waitCh)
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
	return q.deliver(src.wake())
}

// TestController_DeliveredStartConsumesWake pins the consume arm: the
// parked worker takes the wake, attempts the item it carries as a delivery,
// and a start settles the wake by consuming it — nothing is forwarded.
func TestController_DeliveredStartConsumesWake(t *testing.T) {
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
	var p parkingAddWork
	go deliverWhenParked(&q, &p, src, time.Now().Add(4*time.Second))

	if err := executeOne(ctx, &q, p.addWork, nil); err != nil {
		t.Fatalf("expected the delivered item to start, got err=%v", err)
	}
	if !delivered.Load() {
		t.Fatal("the carried item's attempt must be a delivery")
	}
	if got := src.forwards.Load(); got != 0 {
		t.Fatalf("a consumed wake must not be forwarded, got %d forwards", got)
	}
}

// TestController_DeliveredDeclineForwardsWake pins the forward arm: the
// delivered item declines again, so the wake is forwarded once, after the
// attempt, and the worker parks again holding nothing.
func TestController_DeliveredDeclineForwardsWake(t *testing.T) {
	q := Accepted[testWake]{}
	q.Init(nil, nil)

	src := &countingSource{}
	var tries atomic.Int32
	src.item = newWorkItem(func(ctx context.Context, ex Execution) error {
		tries.Add(1)
		return nil // declines: back at the resource
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var p parkingAddWork
	go func() {
		deliverWhenParked(&q, &p, src, time.Now().Add(4*time.Second)) //nolint:contextcheck // the event, not a call chain
		// The attempt declines and the wake comes back; then the worker
		// parks again, and the drive is ended.
		for src.forwards.Load() == 0 && ctx.Err() == nil {
			runtime.Gosched()
		}
		for p.parks.Load() < 2 && ctx.Err() == nil {
			runtime.Gosched()
		}
		cancel()
	}()

	err := executeOne(ctx, &q, p.addWork, nil)
	if err == nil {
		t.Fatal("expected the drive to end cancelled")
	}
	if got := tries.Load(); got != 1 {
		t.Fatalf("expected exactly one delivered attempt, got %d", got)
	}
	if got := src.forwards.Load(); got != 1 {
		t.Fatalf("expected the unused wake forwarded exactly once, got %d", got)
	}
}

// TestController_ConfirmDeclinesParkOnArrival pins the park's confirm: work
// accepted between the pass and the registration is found under the
// registration, the park is declined, and the next pass starts it with no
// park taken.
func TestController_ConfirmDeclinesParkOnArrival(t *testing.T) {
	q := Accepted[testWake]{}
	q.Init(nil, nil)

	started := false
	work := newWorkItem(func(ctx context.Context, ex Execution) error {
		ex.Starting()
		started = true
		return nil
	})
	parks := 0
	addWorkFn := func(context.Context, <-chan testWake) (r AddWorkResult[testWake]) {
		parks++
		r.Failed(ErrEndOfWork)
		return r
	}
	q.Accept(work)
	if err := executeOne(context.Background(), &q, addWorkFn, nil); err != nil {
		t.Fatalf("ExecuteOne: %v", err)
	}
	if !started || parks != 0 {
		t.Fatalf("expected the accepted work started without a park, got started=%v parks=%d", started, parks)
	}
}
