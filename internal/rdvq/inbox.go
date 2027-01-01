// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package rdvq

import (
	"math/bits"
	"sync/atomic"

	"github.com/petenewcomb/streampool/internal/dll"
)

// inboxState is the lifecycle state of an inbox, held in the low bits of the atomic
// state word alongside a monotonic generation. The generation is bumped on EXACTLY
// one transition — abandon — the single point at which a receiver disowns a waiting
// registration a sender may already have taken: a sender that unlinked the inbox as
// waiting@g and then claimDelivers at g fails the instant abandon advanced it to
// free@(g+1). See docs/rdvq-inbox-reclamation.md.
type inboxState uint64

const (
	inboxFree       inboxState = iota // pooled / not registered / disowned-by-abandon
	inboxWaiting                      // registered; receiver may take a value on ch
	inboxDelivering                   // a sender claimed and is sending the value into ch
	inboxStateCount                   // trailing iota — number of states
)

// genShift reserves the low bits of the state word for inboxState; the generation
// occupies the rest. Derived from the state count, so adding a state widens it
// automatically. (var, not const: bits.Len is not constant.)
var (
	inboxGenShift  = uint(bits.Len(uint(inboxStateCount - 1)))
	inboxStateMask = uint64(1)<<inboxGenShift - 1
)

func inboxPack(gen uint64, s inboxState) uint64 { return gen<<inboxGenShift | uint64(s) }

// inbox provides per-receive-operation buffering for direct handoff from senders.
// Each inbox is dedicated to a specific receive operation receiving items from a
// specific Queue/Handoff/Waiters.
type inbox[T any] struct {
	// Links places a waiting inbox in its queue's collection (see inboxList
	// and inboxStacks), whose mutex guards them.
	dll.Links[*inbox[T]]
	// stack is the stack of an inboxStacks this inbox was last pushed onto.
	// Only the owning receiver reads or writes it.
	stack      *inboxStack[T]
	ch         chan T
	state      atomic.Uint64 // (gen << inboxGenShift) | inboxState
	wasEmptied bool          // set by the caller's selectFn when it received a value on ch
	// recipient marks a listener inbox: a registration with no receiver
	// blocked on it. The sender that claims it gives the value to recipient
	// instead of sending on ch, and reclaims the inbox itself
	// (docs/rdvq-inbox-reclamation.md, "Listener inboxes"). nil for an inbox
	// a receiver waits on.
	recipient Recipient[T]
}

// Init implements [omnipool.Initer]: it allocates the cap-1 buffered channel for a
// freshly created inbox (generation 0, state free). (Inboxes constructed directly,
// e.g. in tests, leave ch nil and allocate lazily in inboxOnlyQueue.PopFrontFunc.)
func (ib *inbox[T]) Init() { ib.ch = make(chan T, 1) }

// Reset implements [omnipool.Resetter]: on return to the pool it clears the per-op
// receive flag and leaves the inbox free at its CURRENT generation (NOT bumped — only
// abandon bumps), keeping the drained channel. Implementing Reset also prevents
// omnipool's default whole-struct zeroing, which would nil the channel and the gen.
func (ib *inbox[T]) Reset() {
	if ib.Linked() {
		panic("rdvq: inbox returned to the pool while linked")
	}
	ib.wasEmptied = false
	ib.recipient = nil
	g := ib.state.Load() >> inboxGenShift
	ib.state.Store(inboxPack(g, inboxFree))
}

// loadState reads the current generation and state.
func (ib *inbox[T]) loadState() (gen uint64, s inboxState) {
	w := ib.state.Load()
	return w >> inboxGenShift, inboxState(w & inboxStateMask)
}

// register transitions free@g → waiting@g (receiver). Uncontended: only the owning
// receiver ever touches a free inbox — senders skip any hint not in inboxWaiting.
func (ib *inbox[T]) register(g uint64) bool {
	return ib.state.CompareAndSwap(inboxPack(g, inboxFree), inboxPack(g, inboxWaiting))
}

// claimDeliver transitions waiting@g → delivering@g (sender), winning exclusive rights
// to send the value into ch. Fails if the receiver abandoned (generation advanced) or
// another sender already claimed.
func (ib *inbox[T]) claimDeliver(g uint64) bool {
	return ib.state.CompareAndSwap(inboxPack(g, inboxWaiting), inboxPack(g, inboxDelivering))
}

// finishReceive transitions delivering@g → free@g (receiver) once the delivered value
// has been drained from ch. No generation bump.
func (ib *inbox[T]) finishReceive(g uint64) bool {
	return ib.state.CompareAndSwap(inboxPack(g, inboxDelivering), inboxPack(g, inboxFree))
}

// finishListener transitions delivering@g → free@(g+1) (sender) once a
// listener's recipient has received: the sender, not a receiver, frees a listener, and the
// registrar may still be about to try abandon(g) after losing to the claim. The
// bump makes that stale abandon fail even if the inbox has been reused since.
func (ib *inbox[T]) finishListener(g uint64) bool {
	return ib.state.CompareAndSwap(inboxPack(g, inboxDelivering), inboxPack(g+1, inboxFree))
}

// abandon transitions waiting@g → free@(g+1) (receiver) — with finishListener,
// one of the two generation bumps.
// Wins iff no sender has claimed; the bump inerts any sender that unlinked the inbox at
// waiting@g (its claimDeliver at g now fails), so the disowned registration can never
// produce a delivery.
func (ib *inbox[T]) abandon(g uint64) bool {
	return ib.state.CompareAndSwap(inboxPack(g, inboxWaiting), inboxPack(g+1, inboxFree))
}

// channel returns the inbox's channel for use in select statements. Returns nil if the
// inbox itself is nil. Panics if called when no channel has been allocated, which
// should only happen if it is called outside of a selectFn callback.
func (ib *inbox[T]) channel() <-chan T {
	if ib == nil {
		return nil
	}
	ch := ib.ch
	if ch == nil {
		panic("inbox channel is nil")
	}
	return ch
}

func (ib *inbox[T]) emptyPending() { ib.wasEmptied = false }

// emptied marks the inbox as having been successfully emptied of a value. Must be
// called by the caller's selectFn after it receives from the inbox channel.
func (ib *inbox[T]) emptied() { ib.wasEmptied = true }
