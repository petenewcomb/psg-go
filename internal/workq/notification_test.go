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

// countingSource records forwards, standing in for a pool whose wake died
// unused.
type countingSource struct {
	forwards atomic.Int64
}

func (s *countingSource) ForwardWake() { s.forwards.Add(1) }

// deliverWake lands one source-carrying wake on the queue's waiter set,
// retrying until a parked worker takes it or the deadline passes (the
// caller's own assertions catch an undelivered wake). It probes with a nil
// miss handler — a dropped miss, not a persisted credit — because a credit
// would abort the worker's next park and keep the wake from ever landing.
func deliverWake(q *Accepted, src *countingSource, deadline time.Time) bool {
	for !q.waiters.Notify(rdvq.NewNotification(src), nil) {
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
	q := Accepted{}
	q.Init(nil)

	work := newWorkItem(func(ctx context.Context, ex Execution) error {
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

// TestController_ConsumesWakeOnPostponedStart pins the consume arm: when the
// wake's retry sweep starts the postponed item, the wake was used
// productively and nothing is forwarded.
func TestController_ConsumesWakeOnPostponedStart(t *testing.T) {
	q := Accepted{}
	q.Init(nil)

	tries := 0
	work := newWorkItem(func(ctx context.Context, ex Execution) error {
		tries++
		if tries == 1 {
			return nil // first attempt postpones
		}
		ex.Starting()
		return nil
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	src := &countingSource{}
	go deliverWake(&q, src, time.Now().Add(4*time.Second))

	q.fresh.PushBack(work)
	err := q.ExecuteOne(ctx, blockingAddWork, nil)
	if err != nil {
		t.Fatalf("expected the postponed item to start, got err=%v", err)
	}
	if got := src.forwards.Load(); got != 0 {
		t.Fatalf("a consumed wake must not be forwarded, got %d forwards", got)
	}
}
