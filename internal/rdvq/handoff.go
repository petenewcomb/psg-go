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
// It pairs the inbox tier (inboxStackQueue — receiver-owned mailboxes, LIFO) with two
// parks: inboxWaiters, where a blocking sender waits for a receiver, and backlogWaiters,
// where a receiver waits for a backlog arrival. The backlog is unbounded because admission
// happens upstream of the handoff (a permit gate, a wave's in-flight limit): every value
// that reaches it is already admitted, so the handoff never refuses.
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
	inboxes inboxStackQueue[T]
	// inboxWaiters parks a sender whose push found no waiting receiver. A receiver wakes
	// one when it registers its inbox (PopFrontFunc below).
	inboxWaiters Waiters[Nudge]
	// backlog holds values pushed by senders that may not block and found no waiting
	// receiver. A receiver drains it ahead of registering an inbox, so backlog values are
	// served before parked senders.
	backlog nbcq.Queue[T]
	// backlogWaiters parks a receiver whose pop found the backlog empty. A backlog push
	// wakes one. The wake carries no obligation and can be lost — a receiver that finds
	// the backlog empty re-parks, and one leaving on another case (an idle timeout) drops
	// a wake that landed on its abandoned registration — so a backlog value's claim on a
	// receiver is the owner's to record: BacklogFunc on the push, the receiver's
	// backlogged report on the pop.
	backlogWaiters Waiters[Nudge]
}

// Init initializes the Handoff. Must be called before any other operation.
func (h *Handoff[T]) Init() {
	h.inboxes.Init()
	h.inboxWaiters.Init(nil)
	h.backlog.Init()
	h.backlogWaiters.Init(nil)
}

// BacklogFunc is the "about to backlog" seam of [Handoff.Accept]: it runs when no receiver
// is waiting, before the value joins the backlog, so an owner that supplies receivers on
// demand records the demand before any receiver can meet it.
type BacklogFunc = func()

// Accept takes value without blocking: a waiting receiver gets it directly, else
// backlogFn runs, value joins the backlog, and one parked receiver is woken.
//
//nolint:contextcheck // background context used only for tracing
func (h *Handoff[T]) Accept(value T, backlogFn BacklogFunc) {
	traceRegion := "rdvq.Handoff.Accept"
	trace.Logf(context.Background(), traceRegion, "Handoff=%p", h)

	if h.inboxes.TryPushBack(value) {
		return
	}
	backlogFn()
	h.backlog.PushBack(value)
	h.backlogWaiters.Notify(Nudge{})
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
// Returns true once value is delivered; false when selectFn returned without a wake (e.g.
// the caller's ctx was cancelled). A woken sender that loses the rendezvous to a peer
// simply re-parks for the next receiver — senders are never stale, so the wake carries
// no obligation.
//
//nolint:contextcheck // background context used only for tracing
func (h *Handoff[T]) PushBackFunc(value T, selectFn WaitSelectFunc[Nudge]) (delivered bool) {
	traceRegion := "rdvq.Handoff.PushBackFunc"
	defer trace.StartRegion(context.Background(), traceRegion).End()
	trace.Logf(context.Background(), traceRegion, "Handoff=%p", h)

	for {
		if h.inboxes.TryPushBack(value) {
			return true
		}
		// No waiting receiver: park. WaitFunc registers this sender, runs the confirm
		// (the recheck that closes the miss→register race), then calls selectFn to block.
		received := h.inboxWaiters.WaitFunc(
			func() bool {
				delivered = h.inboxes.TryPushBack(value)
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
	if h.PushBackFunc(value, func(waitCh <-chan Nudge) bool {
		var received bool
		received, err = BasicWaitSelect(ctx, waitCh)
		return received
	}) {
		return nil
	}
	return err
}

// HandoffPopResult is what a [HandoffPopSelectFunc] reports back: which of the two
// channels fired. The zero value means neither did (e.g. ctx cancellation or an idle
// timeout). Declare it as a named return and call the matching method from the select
// case that fired:
//
//	func selectFn(inboxCh <-chan T, backlogCh <-chan Nudge) (result HandoffPopResult[T]) {
//	    select {
//	    case v := <-inboxCh:
//	        result.InboxEmptied(v)
//	    case <-backlogCh:
//	        result.BacklogReady()
//	    case <-ctx.Done():
//	    }
//	    return
//	}
type HandoffPopResult[T any] struct {
	inboxValue   T
	inboxEmptied bool
	backlogReady bool
}

// InboxEmptied records that the select received value from the inbox channel.
// PopFrontFunc marks the inbox emptied on the caller's behalf. Panics if either method
// was already called.
func (r *HandoffPopResult[T]) InboxEmptied(value T) {
	if r.inboxEmptied || r.backlogReady {
		panic("rdvq.HandoffPopResult.InboxEmptied: a result was already recorded")
	}
	r.inboxValue = value
	r.inboxEmptied = true
}

// BacklogReady records that the select received the backlog wake. Panics if either
// method was already called.
func (r *HandoffPopResult[T]) BacklogReady() {
	if r.inboxEmptied || r.backlogReady {
		panic("rdvq.HandoffPopResult.BacklogReady: a result was already recorded")
	}
	r.backlogReady = true
}

// HandoffPopSelectFunc handles the receiver-side select for [Handoff.PopFrontFunc]. It
// receives the registered inbox's channel and the backlog wake channel and reports which
// fired; a zero result means selectFn took some other case (e.g. ctx.Done or an idle
// timeout) and PopFrontFunc reports no value.
type HandoffPopSelectFunc[T any] = func(inboxCh <-chan T, backlogCh <-chan Nudge) HandoffPopResult[T]

// BasicHandoffPopSelect is the stock ctx-only [HandoffPopSelectFunc] body: it selects on
// the inbox channel, the backlog wake, and ctx.Done(), reporting ctx.Err() on
// cancellation. A receiver that also wants an idle timeout composes its own selectFn that
// adds the timer case (the executor pool's scale-to-zero), so Handoff needs no idle param.
func BasicHandoffPopSelect[T any](
	ctx context.Context, inboxCh <-chan T, backlogCh <-chan Nudge,
) (result HandoffPopResult[T], err error) {
	traceRegion := "rdvq.BasicHandoffPopSelect"
	trace.Logf(ctx, traceRegion, "entering select: inboxCh=%p, backlogCh=%p", inboxCh, backlogCh)
	select {
	case v := <-inboxCh:
		trace.Logf(ctx, traceRegion, "received value from inboxCh=%p", inboxCh)
		result.InboxEmptied(v)
	case <-backlogCh:
		trace.Logf(ctx, traceRegion, "received wake from backlogCh=%p", backlogCh)
		result.BacklogReady()
	case <-ctx.Done():
		trace.Logf(ctx, traceRegion, "received context done signal")
		err = ctx.Err()
	}
	return result, err
}

// PopFrontFunc receives a value: from the backlog if one rests there, else by registering
// a receiver inbox (borrowed and reclaimed internally) and blocking via selectFn until a
// sender hands off a value, a backlog push wakes this receiver, or selectFn takes another
// case. The backlog park is the standard register-then-recheck (the confirm pops the
// backlog again after registering), and the inbox is registered only once that confirm
// says the receiver will wait, so a confirm that finds a value never leaves an inbox a
// racing sender could also fill. Registering the inbox wakes one parked sender — the inbox
// is in the collection by then, so the woken sender's handoff finds it (a no-op if none is
// parked: a sender parking later rechecks and finds the inbox via its confirm, so nothing
// is lost).
//
// Returns the value and ok on receipt — including an orphan a racing sender left behind
// — with backlogged reporting whether it came from the backlog (the counterpart of the
// push's BacklogFunc), or the zero value and false when selectFn signalled completion
// without one (e.g. ctx cancel or idle timeout). A receiver that leaves with a direct value
// while also holding a backlog wake passes the wake on, so the backlog value is not stalled
// behind an already-satisfied receiver. An abandoned inbox is dropped (left in the
// collection with a marker a later sender's TryPushBack drains).
//
//nolint:contextcheck // background context used only for tracing
func (h *Handoff[T]) PopFrontFunc(selectFn HandoffPopSelectFunc[T]) (value T, backlogged, ok bool) {
	traceRegion := "rdvq.Handoff.PopFrontFunc"
	defer trace.StartRegion(context.Background(), traceRegion).End()
	trace.Logf(context.Background(), traceRegion, "Handoff=%p", h)

	// The inbox is borrowed only when the receiver is actually about to wait, so a pop
	// satisfied from the backlog touches no inbox; the same inbox serves every retry.
	var ib *inbox[T]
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
		woken := h.backlogWaiters.WaitFunc(
			func() bool {
				value, ok = h.backlog.TryPopFront()
				backlogged = ok
				return !ok // park only if the recheck still found the backlog empty
			},
			func(waitCh <-chan Nudge) bool {
				if ib == nil {
					ib = h.inboxes.borrowInbox()
				}
				var backlogReady bool
				h.inboxes.PopFrontFunc(
					ib,
					func(v T) { value, ok = v, true }, // orphan drain: a racing sender delivered late
					func(ib *inbox[T]) {
						h.inboxWaiters.Notify(Nudge{})
						result := selectFn(ib.channel(), waitCh)
						if result.inboxEmptied {
							ib.emptied()
							value, ok = result.inboxValue, true
						}
						backlogReady = result.backlogReady
					},
				)
				return backlogReady
			},
		)
		if ok {
			if woken {
				h.backlogWaiters.Notify(Nudge{})
			}
			return value, backlogged, true
		}
		if !woken {
			return value, false, false
		}
		// Woken by a backlog push; loop and pop it.
	}
}

// PopFront receives a value, blocking until one arrives or ctx is cancelled. The ctx-only
// convenience over [Handoff.PopFrontFunc]: its selectFn just blocks on the two channels
// and ctx. An executor pool layers an idle timeout into its own selectFn instead
// (scale-to-zero), which is exactly why the seam exists.
func (h *Handoff[T]) PopFront(ctx context.Context) (T, error) {
	var err error
	value, _, ok := h.PopFrontFunc(func(inboxCh <-chan T, backlogCh <-chan Nudge) HandoffPopResult[T] {
		var result HandoffPopResult[T]
		result, err = BasicHandoffPopSelect(ctx, inboxCh, backlogCh)
		return result
	})
	if ok {
		// A value won the race even if ctx also fired; ctx cancel only affects future ops.
		return value, nil
	}
	var zero T
	return zero, err
}
