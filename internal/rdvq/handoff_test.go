// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package rdvq

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestHandoff_BasicRendezvous: a value PushBack'd is received by a PopFront.
func TestHandoff_BasicRendezvous(t *testing.T) {
	chk := require.New(t)
	var h Handoff[int]
	h.Init()

	done := make(chan error, 1)
	go func() { done <- h.PushBack(context.Background(), 42) }()

	got, err := h.PopFront(context.Background())
	chk.NoError(err)
	chk.Equal(42, got)
	chk.NoError(<-done, "PushBack returns once handed off")
}

// TestHandoff_SenderBlocksThenDelivers: PushBack does not return until a receiver appears
// — the unbuffered (no drop-and-go) property.
func TestHandoff_SenderBlocksThenDelivers(t *testing.T) {
	chk := require.New(t)
	var h Handoff[int]
	h.Init()

	done := make(chan error, 1)
	go func() { done <- h.PushBack(context.Background(), 7) }()

	select {
	case err := <-done:
		t.Fatalf("PushBack returned with no waiting receiver: %v", err)
	case <-time.After(30 * time.Millisecond):
	}

	got, err := h.PopFront(context.Background())
	chk.NoError(err)
	chk.Equal(7, got)
	chk.NoError(<-done)
}

// TestHandoff_PushBackCtxCancel: a parked sender unblocks with ctx.Err() on cancel.
func TestHandoff_PushBackCtxCancel(t *testing.T) {
	chk := require.New(t)
	var h Handoff[int]
	h.Init()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.PushBack(ctx, 1) }()

	time.Sleep(30 * time.Millisecond) // let it park
	cancel()
	chk.ErrorIs(<-done, context.Canceled)
}

// TestHandoff_PopFrontCtxCancel: a waiting receiver unblocks with ctx.Err() on cancel.
func TestHandoff_PopFrontCtxCancel(t *testing.T) {
	chk := require.New(t)
	var h Handoff[int]
	h.Init()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := h.PopFront(ctx)
		done <- err
	}()

	time.Sleep(30 * time.Millisecond) // let it park
	cancel()
	chk.ErrorIs(<-done, context.Canceled)
}

// TestHandoff_ConcurrentExactlyOnce: under many concurrent senders and receivers every
// value is delivered exactly once — no lost wakeup (a parked sender never stranded while
// a receiver waits) and no duplicate. Run with -race for the memory-ordering check.
func TestHandoff_ConcurrentExactlyOnce(t *testing.T) {
	chk := require.New(t)
	var h Handoff[int]
	h.Init()

	const senders, receivers, perSender = 24, 8, 64
	const total = senders * perSender

	seen := make([]atomic.Int32, total)
	var received atomic.Int64
	var sendFail atomic.Int64

	ctx, cancel := context.WithCancel(context.Background())

	var rwg sync.WaitGroup
	for range receivers {
		rwg.Add(1)
		go func() {
			defer rwg.Done()
			for {
				v, err := h.PopFront(ctx)
				if err != nil {
					return // ctx cancelled — no more work
				}
				seen[v].Add(1)
				received.Add(1)
			}
		}()
	}

	var swg sync.WaitGroup
	for s := range senders {
		swg.Add(1)
		go func(base int) {
			defer swg.Done()
			for i := range perSender {
				if err := h.PushBack(ctx, base+i); err != nil {
					sendFail.Add(1)
				}
			}
		}(s * perSender)
	}
	swg.Wait() // every value handed off

	// Wait for every handed-off value to be processed (bounded, so a lost value fails
	// rather than hangs the suite).
	deadline := time.Now().Add(5 * time.Second)
	for received.Load() < total {
		if time.Now().After(deadline) {
			t.Fatalf("only %d/%d values received — a wakeup was lost", received.Load(), total)
		}
		time.Sleep(time.Millisecond)
	}

	cancel()
	rwg.Wait()

	chk.Zero(sendFail.Load(), "no PushBack should fail before cancellation")
	for v := range total {
		chk.Equal(int32(1), seen[v].Load(), "value %d delivered exactly once", v)
	}
}

// TestHandoff_AcceptDirect: Accept hands the value straight to a waiting receiver and
// reports it did not backlog.
func TestHandoff_AcceptDirect(t *testing.T) {
	chk := require.New(t)
	var h Handoff[int]
	h.Init()

	got := make(chan int, 1)
	go func() {
		v, _ := h.PopFront(context.Background())
		got <- v
	}()
	// Wait until the receiver is registered, then Accept must not backlog.
	chk.Eventually(func() bool {
		if !receiverWaiting(&h) {
			return false
		}
		h.Accept(5, func() { t.Error("a waiting receiver takes the value directly") }, nil)
		return true
	}, time.Second, time.Millisecond)
	chk.Equal(5, <-got)
}

// TestHandoff_AcceptBacklogsThenWakes: with no receiver, Accept backlogs and returns at
// once; a receiver arriving later drains the backlog; a receiver already parked is woken.
func TestHandoff_AcceptBacklogsThenWakes(t *testing.T) {
	chk := require.New(t)
	var h Handoff[int]
	h.Init()

	backlogged := 0
	count := func() { backlogged++ }
	h.Accept(1, count, nil)
	h.Accept(2, count, nil)
	chk.Equal(2, backlogged, "no receiver: backlogged")
	got, err := h.PopFront(context.Background())
	chk.NoError(err)
	chk.Equal(1, got, "the backlog is FIFO")
	got, err = h.PopFront(context.Background())
	chk.NoError(err)
	chk.Equal(2, got)

	// A parked receiver is woken by a backlog push.
	recv := make(chan int, 1)
	go func() {
		v, _ := h.PopFront(context.Background())
		recv <- v
	}()
	chk.Eventually(func() bool { return receiverWaiting(&h) }, time.Second, time.Millisecond)
	h.Accept(3, func() {}, nil)
	select {
	case v := <-recv:
		chk.Equal(3, v)
	case <-time.After(time.Second):
		t.Fatal("parked receiver not woken by a backlog push")
	}
}

// TestHandoff_BacklogServedBeforeParkedSender: a receiver drains the backlog ahead of a
// parked blocking sender.
func TestHandoff_BacklogServedBeforeParkedSender(t *testing.T) {
	chk := require.New(t)
	var h Handoff[int]
	h.Init()

	parked := make(chan error, 1)
	go func() { parked <- h.PushBack(context.Background(), 10) }()
	select {
	case err := <-parked:
		t.Fatalf("PushBack returned with no receiver: %v", err)
	case <-time.After(30 * time.Millisecond):
	}
	backlogged := false
	h.Accept(20, func() { backlogged = true }, nil)
	chk.True(backlogged, "the parked sender is not a receiver: backlogged")

	got, err := h.PopFront(context.Background())
	chk.NoError(err)
	chk.Equal(20, got, "backlog first")
	got, err = h.PopFront(context.Background())
	chk.NoError(err)
	chk.Equal(10, got, "then the parked sender")
	chk.NoError(<-parked)
}

// TestHandoff_AcceptAfterCancelledReceiver: a receiver that left on ctx cancel leaves no
// registration Accept can be fooled by; the value backlogs and the next receiver gets it.
func TestHandoff_AcceptAfterCancelledReceiver(t *testing.T) {
	chk := require.New(t)
	var h Handoff[int]
	h.Init()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := h.PopFront(ctx)
		done <- err
	}()
	chk.Eventually(func() bool { return receiverWaiting(&h) }, time.Second, time.Millisecond)
	cancel()
	chk.ErrorIs(<-done, context.Canceled)

	h.Accept(7, func() {}, nil)
	got, err := h.PopFront(context.Background())
	chk.NoError(err)
	chk.Equal(7, got)
}

type popResult struct {
	value      int
	backlogged bool
	ok         bool
}

// popAsync runs PopFrontFunc with selectFn on its own goroutine.
func popAsync(h *Handoff[int], selectFn HandoffPopSelectFunc[int]) <-chan popResult {
	out := make(chan popResult, 1)
	go func() {
		v, b, ok := h.PopFrontFunc(selectFn, nil)
		out <- popResult{v, b, ok}
	}()
	return out
}

// TestHandoff_AcceptWakesReceiverRegisteredDuringBacklog: a receiver that registers after
// Accept's direct try missed and before its push confirms an empty backlog and waits;
// Accept's look after the push wakes it to the backlog.
func TestHandoff_AcceptWakesReceiverRegisteredDuringBacklog(t *testing.T) {
	chk := require.New(t)
	var h Handoff[int]
	h.Init()

	var got <-chan popResult
	h.Accept(5, func() {
		got = popAsync(&h, func(inboxCh <-chan Delivery[int]) (result HandoffPopResult[int]) {
			result.Received(<-inboxCh)
			return result
		})
		chk.Eventually(func() bool { return receiverWaiting(&h) }, time.Second, time.Millisecond)
	}, nil)
	select {
	case r := <-got:
		chk.Equal(popResult{5, true, true}, r)
	case <-time.After(time.Second):
		chk.Fail("the backlogged value stranded behind a waiting receiver")
	}
}

// TestHandoff_WakeWithEmptyBacklogRegistersAgain: a receiver woken to a backlog another
// receiver already emptied registers its inbox again and waits.
func TestHandoff_WakeWithEmptyBacklogRegistersAgain(t *testing.T) {
	chk := require.New(t)
	var h Handoff[int]
	h.Init()

	got := popAsync(&h, func(inboxCh <-chan Delivery[int]) (result HandoffPopResult[int]) {
		result.Received(<-inboxCh)
		return result
	})
	chk.Eventually(func() bool { return receiverWaiting(&h) }, time.Second, time.Millisecond)
	chk.True(h.inboxes.TryPushBack(Delivery[int]{wake: true}))
	chk.Eventually(func() bool { return receiverWaiting(&h) }, time.Second, time.Millisecond)
	select {
	case r := <-got:
		chk.Failf("returned on a wake to an empty backlog", "%+v", r)
	default:
	}
	h.Accept(9, func() {}, nil)
	chk.Equal(popResult{9, false, true}, <-got)
}

// TestHandoff_LeavingReceiverActsOnWake: a wake that claims the inbox as the receiver
// leaves is acted on — the receiver pops the backlog once and returns what it finds.
func TestHandoff_LeavingReceiverActsOnWake(t *testing.T) {
	for _, tc := range []struct {
		name    string
		backlog bool
		want    popResult
	}{
		{"value", true, popResult{3, true, true}},
		{"empty", false, popResult{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chk := require.New(t)
			var h Handoff[int]
			h.Init()
			v, b, ok := h.PopFrontFunc(func(<-chan Delivery[int]) HandoffPopResult[int] {
				// The select takes another case, and meanwhile a sender wakes this
				// receiver to the backlog.
				if tc.backlog {
					h.backlog.PushBack(3)
				}
				chk.True(h.inboxes.TryPushBack(Delivery[int]{wake: true}))
				return HandoffPopResult[int]{}
			}, nil)
			chk.Equal(tc.want, popResult{v, b, ok})
			chk.True(h.backlog.Empty())
		})
	}
}

// receiverWaiting reports whether a receiver inbox is registered on h.
func receiverWaiting[T any](h *Handoff[T]) bool {
	return !h.inboxes.empty()
}

// recordingPop runs PopFrontFunc on its own goroutine with a select that takes the first
// delivery, recording every value receivedFn is given.
func recordingPop(h *Handoff[int], received chan<- int) <-chan popResult {
	out := make(chan popResult, 1)
	go func() {
		v, b, ok := h.PopFrontFunc(func(inboxCh <-chan Delivery[int]) (result HandoffPopResult[int]) {
			result.Received(<-inboxCh)
			return result
		}, func(v int) { received <- v })
		out <- popResult{v, b, ok}
	}()
	return out
}

// TestHandoff_ClaimFnFillsTheDelivery pins the claim seam: claimFn runs once per delivery,
// after the claim and before the send, and the value it leaves is what the receiver gets
// and what receivedFn sees. A send that finds no receiver claims nothing.
func TestHandoff_ClaimFnFillsTheDelivery(t *testing.T) {
	chk := require.New(t)
	var h Handoff[int]
	h.Init()

	claims := 0
	h.Accept(1, func() {}, func(v int) int { claims++; return v })
	chk.Zero(claims, "no receiver waited: nothing was claimed")

	received := make(chan int, 2)
	got := recordingPop(&h, received) // takes the backlogged 1 without waiting
	chk.Equal(popResult{1, true, true}, <-got)
	chk.Empty(received, "a backlogged value is not a delivery")

	got = recordingPop(&h, received)
	chk.Eventually(func() bool { return receiverWaiting(&h) }, time.Second, time.Millisecond)
	h.Accept(2, func() { chk.Fail("a receiver waits") }, func(v int) int { claims++; return v * 10 })
	chk.Equal(popResult{20, false, true}, <-got)
	chk.Equal(20, <-received)
	chk.Equal(1, claims)
}

// TestHandoff_BacklogWakeCarriesClaimedValue pins the seam on a delivery that sends the
// receiver to the backlog: it carries a zero value for claimFn to fill, and receivedFn
// sees it before the receiver takes the backlogged value.
func TestHandoff_BacklogWakeCarriesClaimedValue(t *testing.T) {
	chk := require.New(t)
	var h Handoff[int]
	h.Init()

	received := make(chan int, 2)
	var got <-chan popResult
	h.Accept(5, func() {
		got = recordingPop(&h, received)
		chk.Eventually(func() bool { return receiverWaiting(&h) }, time.Second, time.Millisecond)
	}, func(v int) int {
		chk.Zero(v, "a backlog wake carries a zero value")
		return 77
	})
	chk.Equal(popResult{5, true, true}, <-got)
	chk.Equal(77, <-received)
	chk.Empty(received)
}

// TestHandoff_LateDeliveryReachesReceivedFn pins receivedFn on a delivery that lands as
// the receiver withdraws: it is received, and receivedFn sees it.
func TestHandoff_LateDeliveryReachesReceivedFn(t *testing.T) {
	chk := require.New(t)
	var h Handoff[int]
	h.Init()

	var seen []int
	v, b, ok := h.PopFrontFunc(func(<-chan Delivery[int]) HandoffPopResult[int] {
		chk.True(h.inboxes.TryPushBack(Delivery[int]{value: 4}))
		return HandoffPopResult[int]{} // takes another case
	}, func(v int) { seen = append(seen, v) })
	chk.Equal(popResult{4, false, true}, popResult{v, b, ok})
	chk.Equal([]int{4}, seen)
}
