// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package rdvq

import (
	"context"

	"github.com/petenewcomb/streampool/internal/nbcq"
	"github.com/petenewcomb/streampool/internal/trace"
)

// Handoff is a lock-free rendezvous with a backlog: a value pushed by a sender that may
// block waits until a receiver takes it directly, with LIFO (warmest-first) consumer
// selection; a value pushed by a sender that may not block is taken directly if a receiver
// waits, else rests in an unbounded backlog the next receiver drains before it parks. It
// is the scheduler→executor handoff in the dispatch/execution split, where a runnable body
// must reach an executor without the scheduler dwelling on it.
//
// It pairs the inbox tier (inboxStackQueue — receiver-owned mailboxes, LIFO) with a park,
// inboxWaiters, where a blocking sender waits for a receiver. A waiting receiver has one
// registration, its inbox: a value reaches it there, and so does a wake that sends it to
// the backlog. The backlog is unbounded because admission happens upstream of the handoff
// (a permit gate, a wave's in-flight limit): every value that reaches it is already
// admitted, so the handoff never refuses.
//
// Both sides expose a *Func form whose selectFn is the composable "about to park" seam:
// Handoff supplies the rendezvous bookkeeping (direct handoff, register-then-recheck park,
// wake-on-register, inbox borrow/reclaim) and calls selectFn only when the operation must
// block, so the caller layers in its own select cases (ctx cancellation, an idle timeout)
// and side effects (spawn-on-demand) without Handoff knowing about any of them.
// [Handoff.PushBack] and [Handoff.PopFront] are the ctx-only conveniences over those seams
// — both directly useful and worked examples of the *Func forms.
//
// LIFO consumer selection (inboxStack) is load-bearing for scale-to-zero: work lands on
// the most-recently-parked (warmest) receiver, so receivers deeper in the stack go idle
// and time out. Item order to any one receiver is unaffected.
type Handoff[T any] struct {
	inboxes inboxStackQueue[Delivery[T]]
	// inboxWaiters parks a sender whose push found no waiting receiver. A receiver wakes
	// one when it registers its inbox (PopFrontFunc below).
	inboxWaiters Waiters[Nudge]
	// backlog holds values pushed by senders that may not block and found no waiting
	// receiver. A receiver drains it ahead of registering an inbox, so backlog values are
	// served before parked senders. A backlog value's claim on a receiver is the owner's
	// to record: BacklogFunc on the push, the receiver's backlogged report on the pop.
	backlog nbcq.Queue[T]
}

// Delivery is what a [Handoff] inbox carries: a value, or a wake that sends the receiver
// to the backlog. Its contents are Handoff's own: a [HandoffPopSelectFunc] passes a
// received Delivery to [HandoffPopResult.Received] unread.
type Delivery[T any] struct {
	value T
	wake  bool
}

// Init initializes the Handoff. Must be called before any other operation.
func (h *Handoff[T]) Init() {
	h.inboxes.Init()
	h.inboxWaiters.Init()
	h.backlog.Init()
}

// BacklogFunc is the "about to backlog" seam of [Handoff.Accept]: it runs when no receiver
// is waiting, before the value joins the backlog, so an owner that supplies receivers on
// demand records the demand before any receiver can meet it.
type BacklogFunc = func()

// ClaimFunc is the "about to deliver" seam of the sending operations: it runs each time a
// send has claimed a waiting receiver, before the delivery is sent, and returns the value
// the delivery carries, filled as it needs. A delivery that sends the receiver to the
// backlog carries a zero value for it to fill. The claimed receiver waits for the delivery meanwhile, so ClaimFunc
// must not block.
type ClaimFunc[T any] = func(value T) T

// deliveryClaim adapts a [ClaimFunc] to the inbox tier's claim seam; nil stays nil.
func deliveryClaim[T any](claimFn ClaimFunc[T]) func(Delivery[T]) Delivery[T] {
	if claimFn == nil {
		return nil
	}
	return func(d Delivery[T]) Delivery[T] { return d.claimed(claimFn) }
}

// claimed returns d with its value as claimFn fills it.
func (d Delivery[T]) claimed(claimFn ClaimFunc[T]) Delivery[T] {
	d.value = claimFn(d.value)
	return d
}

// ReceivedFunc is the "delivery received" seam of [Handoff.PopFrontFunc]: it runs on the
// receiver for each delivery it receives, including one that sends it to the backlog, as
// soon as the receiver has it.
type ReceivedFunc[T any] = func(value T)

// Accept takes value without blocking: a waiting receiver gets it directly, else
// backlogFn runs, value joins the backlog, and a receiver found waiting after the push is
// woken to the backlog. A receiver confirms that the backlog is empty after it registers
// its inbox, and Accept looks for a registered inbox after it pushes, so one of the two
// sees the other. claimFn runs for each delivery (see [ClaimFunc]). Accept reports whether
// value joined the backlog.
//
//nolint:contextcheck // background context used only for tracing
func (h *Handoff[T]) Accept(value T, backlogFn BacklogFunc, claimFn ClaimFunc[T]) (backlogged bool) {
	traceRegion := "rdvq.Handoff.Accept"
	trace.Logf(context.Background(), traceRegion, "Handoff=%p", h)

	claim := deliveryClaim(claimFn)
	if h.inboxes.TryPushBackFunc(Delivery[T]{value: value}, claim) {
		return false
	}
	backlogFn()
	h.backlog.PushBack(value)
	h.inboxes.TryPushBackFunc(Delivery[T]{wake: true}, claim)
	return true
}

// PushBackFunc sends value, blocking via selectFn until a receiver takes it. It attempts a
// direct handoff and, on a miss, parks the sender on inboxWaiters — registering this
// sender, then running selectFn (a [WaitSelectFunc]) to do the actual blocking. selectFn
// is the "about to park" seam: it runs only when there was no waiting receiver, so a
// caller fires its spawn-on-demand there and composes the wait (waitCh + ctx + …). The
// park is the standard register-then-recheck: the confirm re-attempts the handoff AFTER
// registering, so a receiver that appears between the failed handoff and the park is taken
// immediately rather than lost.
//
// claimFn runs for each delivery (see [ClaimFunc]). Returns true once value is delivered;
// false when selectFn returned without a wake (e.g. the caller's ctx was cancelled). A
// woken sender that loses the rendezvous to a peer simply re-parks for the next receiver —
// senders are never stale, so the wake carries no obligation.
//
//nolint:contextcheck // background context used only for tracing
func (h *Handoff[T]) PushBackFunc(value T, selectFn WaitSelectFunc[Nudge], claimFn ClaimFunc[T]) (delivered bool) {
	traceRegion := "rdvq.Handoff.PushBackFunc"
	defer trace.StartRegion(context.Background(), traceRegion).End()
	trace.Logf(context.Background(), traceRegion, "Handoff=%p", h)

	claim := deliveryClaim(claimFn)
	for {
		if h.inboxes.TryPushBackFunc(Delivery[T]{value: value}, claim) {
			return true
		}
		// No waiting receiver: park. WaitFunc registers this sender, runs the confirm
		// (the recheck that closes the miss→register race), then calls selectFn to block.
		_, received := h.inboxWaiters.WaitFunc(
			func() bool {
				delivered = h.inboxes.TryPushBackFunc(Delivery[T]{value: value}, claim)
				return !delivered // park only if the recheck still found no receiver
			},
			selectFn,
		)
		if delivered {
			return true
		}
		if !received {
			return false // selectFn exited without a wake (e.g. ctx cancelled)
		}
		// Woken by a registering receiver; loop and retry the handoff. m discarded —
		// senders are never stale, so the wake needs no conservation.
	}
}

// PushBack sends value, blocking until a receiver takes it or ctx is cancelled. The
// ctx-only convenience over [Handoff.PushBackFunc]: its selectFn just blocks on the wait
// channel and ctx. An executor pool layers a spawn-on-demand into its own selectFn instead
// (the block-as-demand hook), which is exactly why the seam exists.
func (h *Handoff[T]) PushBack(ctx context.Context, value T) error {
	var err error
	if h.PushBackFunc(value, func(waitCh <-chan Nudge) (n Nudge, received bool) {
		n, received, err = BasicWaitSelect(ctx, waitCh)
		return n, received
	}, nil) {
		return nil
	}
	return err
}

// HandoffPopResult is what a [HandoffPopSelectFunc] reports back: whether the inbox
// channel fired. The zero value means it did not (e.g. ctx cancellation or an idle
// timeout). Declare it as a named return and call Received from the inbox case:
//
//	func selectFn(inboxCh <-chan Delivery[T]) (result HandoffPopResult[T]) {
//	    select {
//	    case d := <-inboxCh:
//	        result.Received(d)
//	    case <-ctx.Done():
//	    }
//	    return
//	}
type HandoffPopResult[T any] struct {
	delivery Delivery[T]
	received bool
}

// Received records that the select received d from the inbox channel.
// PopFrontFunc marks the inbox emptied on the caller's behalf. Panics if called twice.
func (r *HandoffPopResult[T]) Received(d Delivery[T]) {
	if r.received {
		panic("rdvq.HandoffPopResult.Received: a result was already recorded")
	}
	r.delivery = d
	r.received = true
}

// HandoffPopSelectFunc handles the receiver-side select for [Handoff.PopFrontFunc]. It
// receives the registered inbox's channel and reports whether it fired; a zero result
// means selectFn took some other case (e.g. ctx.Done or an idle timeout) and the receiver
// leaves.
type HandoffPopSelectFunc[T any] = func(inboxCh <-chan Delivery[T]) HandoffPopResult[T]

// BasicHandoffPopSelect is the stock ctx-only [HandoffPopSelectFunc] body: it selects on
// the inbox channel and ctx.Done(), reporting ctx.Err() on cancellation. A receiver that
// also wants an idle timeout composes its own selectFn that adds the timer case (the
// executor pool's scale-to-zero), so Handoff needs no idle param.
func BasicHandoffPopSelect[T any](
	ctx context.Context, inboxCh <-chan Delivery[T],
) (result HandoffPopResult[T], err error) {
	traceRegion := "rdvq.BasicHandoffPopSelect"
	trace.Logf(ctx, traceRegion, "entering select: inboxCh=%p", inboxCh)
	select {
	case d := <-inboxCh:
		trace.Logf(ctx, traceRegion, "received from inboxCh=%p", inboxCh)
		result.Received(d)
	case <-ctx.Done():
		trace.Logf(ctx, traceRegion, "received context done signal")
		err = ctx.Err()
	}
	return result, err
}

// PopFrontFunc receives a value: from the backlog if one rests there, else by registering
// a receiver inbox (borrowed and reclaimed internally) and blocking via selectFn until a
// sender delivers into it or selectFn takes another case. After registering, the receiver
// confirms that the backlog is still empty; if it is not, the receiver withdraws its inbox
// and pops the backlog. Accept pushes before it looks for an inbox to wake, so a value
// that joins the backlog is seen by the confirm or reaches a registered inbox as a wake.
// A wake sends the receiver back to the backlog; if another receiver took the value
// first, it registers again. Registering the inbox wakes one parked sender — the inbox
// is in the collection by then, so the woken sender's handoff finds it (a no-op if none
// is parked: a sender parking later rechecks and finds the inbox via its confirm, so
// nothing is lost).
//
// receivedFn runs for each delivery received (see [ReceivedFunc]).
//
// Returns the value and ok on receipt, with backlogged reporting whether it came from the
// backlog (the counterpart of the push's BacklogFunc), or the zero value and false when
// selectFn signalled completion without one (e.g. ctx cancel or idle timeout). A value a
// sender delivered as the receiver withdrew is received all the same. A wake delivered as
// the receiver left is acted on: the receiver pops the backlog once and returns what it
// finds, since no other registration will send a receiver to that value.
//
//nolint:contextcheck // background context used only for tracing
func (h *Handoff[T]) PopFrontFunc(
	selectFn HandoffPopSelectFunc[T], receivedFn ReceivedFunc[T],
) (value T, backlogged, ok bool) {
	traceRegion := "rdvq.Handoff.PopFrontFunc"
	defer trace.StartRegion(context.Background(), traceRegion).End()
	trace.Logf(context.Background(), traceRegion, "Handoff=%p", h)

	// The inbox is borrowed only when the receiver is actually about to wait, so a pop
	// satisfied from the backlog touches no inbox; the same inbox serves every retry.
	var ib *inbox[Delivery[T]]
	defer func() {
		if ib != nil {
			// PopFrontFunc always leaves ib free; the receiver always reclaims it.
			h.inboxes.reclaimInbox(ib)
		}
	}()

	for {
		if value, ok = h.backlog.TryPopFront(); ok {
			return value, true, true
		}
		if ib == nil {
			ib = h.inboxes.borrowInbox()
		}
		var d Delivery[T]
		received, left := false, false
		if late, isLate := h.inboxes.PopFrontFunc(
			ib,
			h.backlog.Empty,
			func(ib *inbox[Delivery[T]]) {
				h.inboxWaiters.Notify(Nudge{})
				result := selectFn(ib.channel())
				if result.received {
					ib.emptied()
					d, received = result.delivery, true
				}
				left = !result.received
			},
		); isLate {
			d, received = late, true // a sender claimed the inbox as it was withdrawn
		}
		if received && receivedFn != nil {
			receivedFn(d.value)
		}
		if received && !d.wake {
			return d.value, false, true
		}
		if left {
			if received {
				value, ok = h.backlog.TryPopFront()
				return value, ok, ok
			}
			return value, false, false
		}
		// The confirm declined (the backlog is not empty) or a wake arrived: pop it.
	}
}

// PopFront receives a value, blocking until one arrives or ctx is cancelled. The ctx-only
// convenience over [Handoff.PopFrontFunc]: its selectFn just blocks on the inbox channel
// and ctx. An executor pool layers an idle timeout into its own selectFn instead
// (scale-to-zero), which is exactly why the seam exists.
func (h *Handoff[T]) PopFront(ctx context.Context) (T, error) {
	var err error
	value, _, ok := h.PopFrontFunc(func(inboxCh <-chan Delivery[T]) HandoffPopResult[T] {
		var result HandoffPopResult[T]
		result, err = BasicHandoffPopSelect(ctx, inboxCh)
		return result
	}, nil)
	if ok {
		// A value won the race even if ctx also fired; ctx cancel only affects future ops.
		return value, nil
	}
	var zero T
	return zero, err
}
