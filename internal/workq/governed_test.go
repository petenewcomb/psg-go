// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package workq

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/petenewcomb/streampool/internal/rdvq"
	"github.com/stretchr/testify/require"
)

// endOfWorkAddWork is an [AddWorkFunc] that never has work, signalling
// end-of-work so ExecuteOne returns promptly instead of blocking.
func endOfWorkAddWork(
	context.Context, QueueWorkFunc[testWake], *rdvq.Waiters[testWake], func() bool,
) (testWake, error) {
	return testWake{}, ErrEndOfWork
}

// parkBlock is a test [BlockFunc]: a plain park in the governor's waiter set,
// counting each confirmed park (registered, about to block) in parks.
type parkBlock struct{ parks atomic.Int32 }

func (p *parkBlock) block(
	ctx context.Context, _ time.Time, waiters *rdvq.Waiters[testWake], confirm func() bool,
) error {
	return waiters.Wait(ctx, func() bool {
		if !confirm() {
			return false
		}
		p.parks.Add(1)
		return true
	})
}

// The backlog is counted at the fresh door and released at the post-run
// free: two accepted items close a threshold-2 gate, and each drive that
// runs one opens it back by one.
func TestGoverned_BacklogCountsAcceptAndFree(t *testing.T) {
	chk := require.New(t)
	ctx := context.Background()

	var g Governed[testWake]
	g.Init(2)
	ran := 0
	for range 2 {
		g.Accept(newWorkItem(func(_ context.Context, ex Execution[testWake]) error {
			ex.Starting()
			ran++
			return nil
		}))
	}
	chk.Equal(int32(2), g.backlog.depth.Load())
	admitted, err := g.Admit(ctx, nil)
	chk.NoError(err)
	chk.False(admitted, "a closed gate refuses a try at once")

	chk.NoError(g.ExecuteOne(ctx, endOfWorkAddWork, nil))
	chk.Equal(1, ran)
	chk.Equal(int32(1), g.backlog.depth.Load())
	admitted, err = g.Admit(ctx, nil)
	chk.NoError(err)
	chk.True(admitted, "below the threshold the gate is open")

	chk.NoError(g.ExecuteOne(ctx, endOfWorkAddWork, nil))
	chk.Equal(int32(0), g.backlog.depth.Load())
	g.Reset()
}

// A nested dispatch's in-drive door counts too: work queued from inside a
// running body through Execution.Queue enters the backlog.
func TestGoverned_BacklogCountsQueueDoor(t *testing.T) {
	chk := require.New(t)
	ctx := context.Background()

	var g Governed[testWake]
	g.Init(1)
	inner := newWorkItem(func(_ context.Context, ex Execution[testWake]) error {
		ex.Starting()
		return nil
	})
	g.Accept(newWorkItem(func(_ context.Context, ex Execution[testWake]) error {
		ex.Starting()
		ex.Queue(inner)
		return nil
	}))
	chk.NoError(g.ExecuteOne(ctx, endOfWorkAddWork, nil))
	chk.Equal(int32(1), g.backlog.depth.Load(), "the outer left, the inner entered")
	chk.NoError(g.ExecuteOne(ctx, endOfWorkAddWork, nil))
	chk.Equal(int32(0), g.backlog.depth.Load())
}

// Reset asserts a zero backlog: an item counted in and never run is a
// framework bug.
func TestGoverned_ResetPanicsOnBacklog(t *testing.T) {
	chk := require.New(t)
	var g Governed[testWake]
	g.Init(1)
	g.Accept(newWorkItem(func(_ context.Context, ex Execution[testWake]) error {
		ex.Starting()
		return nil
	}))
	// Take the item off fresh without running it, so the queue itself is
	// empty and only the count is wrong.
	_, ok := g.accepted.fresh.TryPopFront()
	chk.True(ok)
	chk.PanicsWithValue("workq: Governed.Reset with nonzero backlog", g.Reset)
}

// Release by chain: with several submitters parked at a closed gate, the
// decrement that opens it wakes one, and each admitted party wakes the next,
// so all are admitted from a single release. Wake-one alone would leave all
// but the first parked forever once the queue is empty and no further
// decrement can come.
func TestGoverned_ReleaseByChain(t *testing.T) {
	chk := require.New(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var g Governed[testWake]
	g.Init(1)
	g.Accept(newWorkItem(func(_ context.Context, ex Execution[testWake]) error {
		ex.Starting()
		return nil
	}))

	const submitters = 4
	var park parkBlock
	var admitted atomic.Int32
	var wg sync.WaitGroup
	for range submitters {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := g.Admit(ctx, park.block)
			if err == nil && ok {
				admitted.Add(1)
			}
		}()
	}
	// Let every submitter reach its park before the single release.
	for park.parks.Load() < submitters {
		time.Sleep(time.Millisecond)
	}
	chk.NoError(g.ExecuteOne(ctx, endOfWorkAddWork, nil))

	wg.Wait()
	chk.Equal(int32(submitters), admitted.Load(), "one release must admit every parked submitter in turn")
	chk.NoError(ctx.Err(), "submitters were left parked")
}

// A nested dispatch's miss is retried before new work starts: it lands on
// postponed, and the next pass attempts postponed before fresh. Were it to
// enter fresh behind other new work, that work would start first — and a
// handler started from it can park the driver before the miss's demand is
// ever attended.
func TestController_NestedMissRetriedBeforeFresh(t *testing.T) {
	chk := require.New(t)
	ctx := context.Background()

	var g Governed[testWake]
	g.Init(100)
	var seq atomic.Int32
	var subTried, laterStarted int32
	sub := newWorkItem(func(_ context.Context, ex Execution[testWake]) error {
		if subTried == 0 {
			subTried = seq.Add(1)
			return nil // a miss: unstarted, waiting
		}
		ex.Starting()
		return nil
	})
	later := newWorkItem(func(_ context.Context, ex Execution[testWake]) error {
		laterStarted = seq.Add(1)
		ex.Starting()
		return nil
	})
	g.Accept(newWorkItem(func(_ context.Context, ex Execution[testWake]) error {
		ex.Starting()
		ex.Queue(sub) // the nested miss, queued while later is already fresh
		return nil
	}))
	g.Accept(later)

	chk.NoError(g.ExecuteOne(ctx, endOfWorkAddWork, nil)) // runs the dispatcher
	chk.NoError(g.ExecuteOne(ctx, endOfWorkAddWork, nil)) // the retry pass
	chk.NotZero(subTried, "the nested miss was retried")
	chk.NotZero(laterStarted, "the fresh work started")
	chk.Less(subTried, laterStarted, "the nested miss must be retried before the fresh work starts")
	chk.NoError(g.ExecuteOne(ctx, endOfWorkAddWork, nil)) // the miss starts
	g.Reset()
}
