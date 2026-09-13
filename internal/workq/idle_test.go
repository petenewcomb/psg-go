// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package workq

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

// awaitParks spins until p has parked n times or ctx ends.
func awaitParks(ctx context.Context, p *parkingAddWork, n int32) {
	for p.parks.Load() < n && ctx.Err() == nil {
		runtime.Gosched()
	}
}

// TestController_ResweepsAfterReadyDecline pins the owed sweep after a
// Ready decline: a worker parked with the queue proven idle is woken by a
// fresh acceptance (no event); the sweep's attempt misses, the confirm
// finds the item Ready, and the re-sweep must attempt it again — the item
// now rests in postponed, where only an event or the debt makes a pass
// look.
func TestController_ResweepsAfterReadyDecline(t *testing.T) {
	q := Accepted[testWake]{}
	q.Init(nil)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	var mayStart []bool
	work := newProbedWorkItem(func(ctx context.Context, ex Execution[testWake]) error {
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

	p := &parkingAddWork{}
	done := make(chan error, 1)
	go func() { done <- q.ExecuteOne(ctx, p.addWork, nil) }()
	awaitParks(ctx, p, 1) // parked on an empty queue: proven idle
	q.Accept(work)
	err := <-done
	if err != nil {
		t.Fatalf("expected the Ready item to start on the re-sweep, got err=%v", err)
	}
	if want := []bool{true, false, true}; !slices.Equal(mayStart, want) {
		t.Errorf("attempts saw MayStart %v, want %v (sweep, confirm, sweep)", mayStart, want)
	}
	// Neither the acceptance nor the Ready decline is an event: the
	// re-sweep is this drive's own debt, paid as one bump when the drive
	// ends having started the item without a proof.
	if got := q.epoch.Load(); got != 2 {
		t.Fatalf("expected the epoch at 2 (the ending drive's payment alone), got %d", got)
	}
}

// TestController_AnnouncesReleasedItemsHeldAcrossEvent pins the requeue's
// bump for items held across an event: a sweeper holds a postponed item
// while an event wakes a parked peer, whose sweep finds nothing and proves
// the queue idle at the event's epoch; the sweeper then starts other work
// and releases the held item to the queue. The next pass must attempt it.
func TestController_AnnouncesReleasedItemsHeldAcrossEvent(t *testing.T) {
	q := Accepted[testWake]{}
	q.Init(nil)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	peer := &parkingAddWork{}
	peerDone := make(chan struct{})
	go func() {
		defer close(peerDone)
		_ = q.ExecuteOne(ctx, peer.addWork, nil)
	}()
	awaitParks(ctx, peer, 1)

	other := newWorkItem(func(ctx context.Context, ex Execution[testWake]) error {
		ex.Starting()
		return nil
	})
	var heldTries atomic.Int32
	held := newWorkItem(func(ctx context.Context, ex Execution[testWake]) error {
		if heldTries.Add(1) > 1 {
			ex.Starting()
			return nil
		}
		// The event, while this item is held: the peer's sweep finds
		// nothing and re-parks with the queue proven idle. Then other
		// work for this sweeper to start, which releases this item.
		q.relay(testWake{}) //nolint:contextcheck // the event, not a call chain
		awaitParks(ctx, peer, 2)
		q.fresh.PushBack(other)
		return nil
	})

	q.fresh.PushBack(held)
	if err := q.ExecuteOne(ctx, blockingAddWork, nil); err != nil {
		t.Fatalf("ExecuteOne: %v", err)
	}
	if heldTries.Load() != 1 {
		t.Fatalf("expected the held item attempted once before the release, got %d", heldTries.Load())
	}
	started, err := q.TryExecuteOne(ctx)
	cancel()
	<-peerDone
	if err != nil || !started {
		t.Fatalf("expected the released item to start on the next pass, got started=%v err=%v", started, err)
	}
	if heldTries.Load() != 2 {
		t.Fatalf("expected the released item attempted again, got %d", heldTries.Load())
	}
}

// TestAccepted_TryExecuteOne_AnnouncesItemsHeldAcrossEvent pins the
// poll's end-of-pass requeue: the poll holds a postponed item while an
// event arrives and a peer proves the queue idle at the event's epoch;
// the poll's return of the item must be announced, so the next poll
// attempts it.
func TestAccepted_TryExecuteOne_AnnouncesItemsHeldAcrossEvent(t *testing.T) {
	q := Accepted[testWake]{}
	q.Init(nil)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	peer := &parkingAddWork{}
	peerDone := make(chan struct{})
	var heldTries atomic.Int32
	held := newWorkItem(func(ctx context.Context, ex Execution[testWake]) error {
		if heldTries.Add(1) > 1 {
			ex.Starting()
			return nil
		}
		// The event, while this item is held (nobody parked: declined),
		// then a peer that sweeps, finds nothing, and parks with the
		// queue proven idle.
		q.relay(testWake{}) //nolint:contextcheck // the event, not a call chain
		go func() {
			defer close(peerDone)
			_ = q.ExecuteOne(ctx, peer.addWork, nil)
		}()
		awaitParks(ctx, peer, 1)
		return nil
	})

	q.fresh.PushBack(held)
	if started, err := q.TryExecuteOne(ctx); started || err != nil {
		t.Fatalf("first poll: started=%v err=%v", started, err)
	}
	started, err := q.TryExecuteOne(ctx)
	cancel()
	<-peerDone
	if err != nil || !started {
		t.Fatalf("expected the returned item to start on the next poll, got started=%v err=%v", started, err)
	}
	if heldTries.Load() != 2 {
		t.Fatalf("expected the returned item attempted again, got %d", heldTries.Load())
	}
}

// TestController_EndingDriveAnnouncesOwedSweep pins the debt's payment: a
// drive whose confirm found a Ready item owes its next pass the sweep, but
// the drive ends first (its context is cancelled), so the debt is paid as
// an announcement and the next poll on the queue attempts the item.
func TestController_EndingDriveAnnouncesOwedSweep(t *testing.T) {
	q := Accepted[testWake]{}
	q.Init(nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var tries atomic.Int32
	work := newProbedWorkItem(func(ctx context.Context, ex Execution[testWake]) error {
		switch tries.Add(1) {
		case 1:
			return nil // the sweep: not ready, postponed
		case 2:
			cancel() // the confirm: would start, but the drive is about to end
			ex.Ready()
			return nil
		default:
			ex.Starting()
			return nil
		}
	})

	p := &parkingAddWork{}
	done := make(chan error, 1)
	go func() { done <- q.ExecuteOne(ctx, p.addWork, nil) }()
	awaitParks(context.Background(), p, 1) // parked on an empty queue: proven idle
	q.Accept(work)
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected the drive to end cancelled, got err=%v", err)
	}
	started, err := q.TryExecuteOne(context.Background())
	if err != nil || !started {
		t.Fatalf("expected the next poll to start the Ready item, got started=%v err=%v", started, err)
	}
	if tries.Load() != 3 {
		t.Fatalf("expected the item attempted by the poll, got %d attempts", tries.Load())
	}
}

// TestController_StartAfterDeclineKeepsOwedSweep pins that a start does not
// discharge the debt: a parked drive (queue proven idle) is woken by two
// acceptances; both miss the sweep, the confirm finds the first Ready and
// stops there, the next pass starts the first and the drive ends. The
// second, never re-probed, must still be attempted — the ending drive pays
// the debt, and the next poll starts it.
func TestController_StartAfterDeclineKeepsOwedSweep(t *testing.T) {
	q := Accepted[testWake]{}
	q.Init(nil)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	var firstTries, secondTries atomic.Int32
	first := newProbedWorkItem(func(ctx context.Context, ex Execution[testWake]) error {
		switch firstTries.Add(1) {
		case 1:
			return nil // the sweep: not ready
		case 2:
			ex.Ready() // the confirm stops here
			return nil
		default:
			ex.Starting()
			return nil
		}
	})
	second := newProbedWorkItem(func(ctx context.Context, ex Execution[testWake]) error {
		if secondTries.Add(1) == 1 {
			return nil // the sweep: not ready; never re-probed
		}
		ex.Starting()
		return nil
	})

	p := &parkingAddWork{}
	done := make(chan error, 1)
	go func() { done <- q.ExecuteOne(ctx, p.addWork, nil) }()
	awaitParks(ctx, p, 1) // parked on an empty queue: proven idle
	q.fresh.PushBack(first)
	q.Accept(second)
	if err := <-done; err != nil {
		t.Fatalf("expected the drive to start the first item, got err=%v", err)
	}
	if firstTries.Load() != 3 || secondTries.Load() != 1 {
		t.Fatalf("expected first attempted 3 times and second once, got %d and %d", firstTries.Load(), secondTries.Load())
	}
	started, err := q.TryExecuteOne(ctx)
	if err != nil || !started {
		t.Fatalf("expected the next poll to start the second item, got started=%v err=%v", started, err)
	}
	if secondTries.Load() != 2 {
		t.Fatalf("expected the second item attempted by the poll, got %d", secondTries.Load())
	}
}
