// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package rdvq

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/petenewcomb/streampool/internal/dll"
	"github.com/petenewcomb/streampool/internal/omnipool"
	"github.com/petenewcomb/streampool/internal/trace"
)

type inboxQueueQueue[T any] = inboxOnlyQueue[T, inboxList[T], inboxQueueTrait[T]]
type inboxShardedQueue[T any] = inboxOnlyQueue[T, inboxStacks[T], inboxShardedQueueTrait[T]]
type inboxStackQueue[T any] = inboxOnlyQueue[T, inboxStacks[T], inboxStackTrait[T]]

// inboxOnlyQueue is rdvq's inbox tier: direct sender-receiver rendezvous
// with no buffering. It is the foundation of [Handoff] and [Waiters].
//
// inboxOnlyQueue eliminates channel contention by giving each receiver a
// dedicated inbox channel. Senders attempt direct handoff to waiting receivers,
// failing immediately if none are available.
//
// A waiting inbox is itself linked into the emptyInboxes collection (see
// inboxList and inboxStacks): a sender unlinks the inbox it delivers to, and a receiver that
// gives up unlinks its own, so the collection holds live registrations only.
//
// The type parameter C represents the concrete collection type, while CT is the
// trait type that provides operations on C and picks which waiting receiver a
// sender takes (inboxQueueTrait: longest-waiting; inboxStackTrait: most recent;
// inboxShardedQueueTrait: longest-waiting of one shard).
type inboxOnlyQueue[T any, C any, CT emptyInboxesTrait[T, C]] struct {
	emptyInboxes C
	// inboxPool recycles drained inboxes that are out of the emptyInboxes collection, so
	// the destination owns inbox storage (no per-receiver map) and a looping receiver
	// allocates nothing in steady state. It is the process-global omnipool.For[inbox[T]]
	// shared across every inboxOnlyQueue of the same T — cross-queue reuse is safe because
	// a sender claims at the generation it read when it unlinked the inbox: if the
	// receiver abandoned in between (which bumps the generation) and the inbox was reused
	// in this or any other queue via the shared pool, the claim fails and the sender
	// moves on.
	inboxPool *omnipool.Pool[inbox[T]]
}

// borrowInbox returns an inbox for a receiver to register and wait on, recycling a
// drained one from the shared pool or allocating (and Init-ing) a fresh one. A pooled
// inbox keeps its (empty) channel and its generation, so reuse re-allocates nothing.
func (q *inboxOnlyQueue[T, C, CT]) borrowInbox() *inbox[T] {
	return q.inboxPool.Get()
}

// reclaimInbox returns a drained, free inbox to the shared pool. PopFrontFunc always
// leaves the inbox free and unlinked (received, received late, or abandoned), so the
// owning receiver always reclaims it. omnipool's Put invokes inbox.Reset (clear the
// per-op flag, re-arm free at the current generation, keep the channel).
func (q *inboxOnlyQueue[T, C, CT]) reclaimInbox(ib *inbox[T]) {
	q.inboxPool.Release(ib)
}

// emptyInboxesTrait is the internal interface for managing collections of
// waiting receiver inboxes. It provides a unified abstraction over FIFO and LIFO
// receiver selection - the queue itself always delivers items in FIFO order, but
// this trait controls which waiting receiver gets the next item.
type emptyInboxesTrait[T any, C any] interface {
	// Init initializes the collection. Must be called before first use.
	Init(c *C)

	// Push links a registered (waiting) inbox into the collection.
	Push(c *C, ib *inbox[T])

	// TryPop unlinks a waiting inbox and returns it with the generation of its
	// registration, read while the inbox was still linked. Returns false if the
	// collection is empty.
	TryPop(c *C) (*inbox[T], uint64, bool)

	// Remove unlinks ib if it is still in the collection and reports whether
	// it was: false means a sender unlinked it first.
	Remove(c *C, ib *inbox[T]) bool

	// Empty reports whether the collection holds no inboxes: a lock-free
	// snapshot, stale the instant it returns, so a false answer is a hint that
	// a receiver may be waiting, never a promise.
	Empty(c *C) bool
}

// Init initializes the queue. Must be called before first use.
func (q *inboxOnlyQueue[T, C, CT]) Init() {
	traceRegion := "rdvq.inboxOnlyQueue.Init"
	defer trace.StartRegion(context.Background(), traceRegion).End()
	trace.Logf(context.Background(), traceRegion, "inboxOnlyQueue=%p, emptyInboxes=%p", q, &q.emptyInboxes)

	var ct CT
	ct.Init(&q.emptyInboxes)
	q.inboxPool = omnipool.For[inbox[T]]()
}

// empty reports whether no receiver is registered: a lock-free snapshot.
func (q *inboxOnlyQueue[T, C, CT]) empty() bool {
	var ct CT
	return ct.Empty(&q.emptyInboxes)
}

// TryPushBack delivers value to a waiting receiver, if one waits.
func (q *inboxOnlyQueue[T, C, CT]) TryPushBack(value T) bool {
	return q.TryPushBackFunc(value, nil)
}

// TryPushBackFunc delivers value to a waiting receiver, if one waits. claimFn,
// if not nil, runs once the send has claimed a receiver and before the value
// is sent, and returns the value to send. The claimed receiver cannot give up
// meanwhile: it waits for the value, however long claimFn takes.
func (q *inboxOnlyQueue[T, C, CT]) TryPushBackFunc(value T, claimFn func(T) T) bool {
	traceRegion := "rdvq.inboxOnlyQueue.TryPushBack"
	defer trace.StartRegion(context.Background(), traceRegion).End()
	trace.Logf(context.Background(), traceRegion, "inboxOnlyQueue=%p", q)

	var ct CT

	// Unlink waiting inboxes until a claim wins. The inbox was waiting, but its
	// receiver may give up between the unlink and the claim; the claim is made at the
	// generation read under the collection's lock, so it fails against a receiver that
	// abandoned since — even if the inbox was already reused, here or in another queue
	// via the shared pool. A sender never reclaims an inbox a receiver waits on — the
	// owning receiver is its sole reclaimer; a listener inbox has no receiver, so the
	// sender that claims it calls its fn and reclaims it.
	for {
		ib, gen, ok := ct.TryPop(&q.emptyInboxes)
		if !ok {
			trace.Logf(context.Background(), traceRegion, "no empty inboxes to try, returning false")
			return false
		}
		if ib.claimDeliver(gen) {
			// Won exclusive delivery rights. The inbox was waiting (its channel empty),
			// so this send is uncontended and never blocks.
			if claimFn != nil {
				value = claimFn(value)
			}
			if r := ib.recipient; r != nil {
				// A listener: no receiver will drain or reclaim it. Give the
				// value to its recipient, then free the inbox with a generation bump (delivering@g →
				// free@(g+1)), so a registrar still about to abandon at g
				// fails, and reclaim it.
				r.Receive(value)
				ib.finishListener(gen)
				q.reclaimInbox(ib)
				trace.Logf(context.Background(), traceRegion, "delivered value to listener inbox=%p, returning true", ib)
				return true
			}
			ib.ch <- value
			trace.Logf(context.Background(), traceRegion, "delivered value to inbox=%p, returning true", ib)
			return true
		}
		// The receiver abandoned after the unlink: try the next.
	}
}

// inboxOnlyPopSelectFunc handles the select operation for PopFrontFunc.
// It should select on the inbox channel. The callback MUST call ib.emptied()
// if a value is received from the inbox.
type inboxOnlyPopSelectFunc[T any] = func(ib *inbox[T])

func basicInboxOnlyPopSelect[T any](ctx context.Context, ib *inbox[T], processFn ProcessValueFunc[T]) error {
	traceRegion := "rdvq.basicInboxOnlyPopSelect"
	inboxCh := ib.channel()
	trace.Logf(ctx, traceRegion, "entering select: inbox=%p, inboxCh=%p", ib, inboxCh)
	select {
	case value := <-inboxCh:
		ib.emptied()
		trace.Logf(ctx, traceRegion, "received value from inbox=%p, inboxCh=%p", ib, inboxCh)
		processFn(value)
		return nil
	case <-ctx.Done():
		trace.Logf(ctx, traceRegion, "received context done signal")
		return ctx.Err()
	}
}

// PopFrontFunc registers ib as a waiting inbox, runs confirmFn, and runs selectFn to
// block on it only if confirmFn reports that the receiver should still wait. confirmFn
// runs while ib is linked, so a sender may deliver into ib before, during, or after it;
// a receiver that declines to wait withdraws ib as one that gives up does.
// On return ib is always drained and free — reclaimable or directly reusable by the
// owning receiver (the sole reclaimer). selectFn must call ib.emptied() iff it
// received a value on ib.channel(). A value a sender delivered just as the
// receiver gave up (the abandon-loses-to-a-claim race) is returned as late: the
// receiver receives it all the same.
//
// Under the generation-stamped state machine (see inbox.go /
// docs/rdvq-inbox-reclamation.md), a registered inbox is linked into the collection, a
// sender delivers only by unlinking it and then winning claimDeliver, and a receiver that
// gives up unlinks its own inbox and abandons: the abandon bumps the generation, so a
// sender that unlinked the inbox first but has not yet claimed can never deliver into it.
//
//nolint:contextcheck // background context used only for tracing
func (q *inboxOnlyQueue[T, C, CT]) PopFrontFunc(
	ib *inbox[T],
	confirmFn func() bool,
	selectFn inboxOnlyPopSelectFunc[T],
) (late T, isLate bool) {
	traceRegion := "rdvq.inboxOnlyQueue.PopFrontFunc"
	defer trace.StartRegion(context.Background(), traceRegion).End()

	var ct CT

	if ib.ch == nil {
		ib.ch = make(chan T, 1)
	}

	// Register free@g → waiting@g (uncontended: only the owning receiver touches a free
	// inbox), then link the inbox into the collection for senders to find.
	g, _ := ib.loadState()
	if !ib.register(g) {
		panic("rdvq: inbox passed to PopFrontFunc was not free")
	}
	ct.Push(&q.emptyInboxes, ib)

	ib.emptyPending()
	if confirmFn() {
		selectFn(ib)
	}

	if ib.wasEmptied {
		// The caller received a value a sender delivered (waiting@g → delivering@g → ch).
		ib.finishReceive(g)
		return late, false
	}
	// The caller did not receive. Leave the collection (a no-op if a sender unlinked the
	// inbox first), then try to abandon this registration.
	ct.Remove(&q.emptyInboxes, ib)
	if ib.abandon(g) {
		// Won: no sender was delivering, and the generation bump (→ g+1) fails the claim
		// of a sender that unlinked the inbox but has not claimed yet. The inbox is free
		// and safe to reclaim or reuse.
		trace.Logf(context.Background(), traceRegion, "abandoned inbox=%p", ib)
		return late, false
	}
	// Lost: a sender claimed delivering@g between register and abandon, so a value is
	// inbound (e.g. the caller's select took ctx/wait just as a sender delivered). Receive
	// it as late.
	late = <-ib.ch
	ib.finishReceive(g)
	trace.Logf(context.Background(), traceRegion, "received late value from inbox=%p", ib)
	return late, true
}

// Listen registers r as a listener: a registration with no receiver blocked
// on it, in the same order as the waiting receivers. It then runs confirmFn.
// If confirmFn reports that the registration should stand, r receives the
// value of the send that takes it, on the sender's goroutine, and Listen
// returns the registration and true. Otherwise Listen withdraws the
// registration and returns false, unless a sender claimed it first, in which
// case r receives (or received) all the same and Listen returns true.
// Exactly one of the two outcomes holds: r receives once, or Listen returns
// false.
//
// A sender may call r while holding its own locks: Receive must be short and
// must not re-enter the sender.
//
//nolint:contextcheck // background context used only for tracing
func (q *inboxOnlyQueue[T, C, CT]) Listen(confirmFn func() bool, r Recipient[T]) (Registration[T], bool) {
	traceRegion := "rdvq.inboxOnlyQueue.Listen"
	defer trace.StartRegion(context.Background(), traceRegion).End()
	if r == nil {
		panic("rdvq: Listen with a nil recipient")
	}

	var ct CT
	ib := q.borrowInbox()
	ib.recipient = r
	g, _ := ib.loadState()
	if !ib.register(g) {
		panic("rdvq: borrowed listener inbox was not free")
	}
	ct.Push(&q.emptyInboxes, ib)
	reg := Registration[T]{ib: ib, gen: g}

	if confirmFn() {
		// Standing: from here the sender that claims it owns the inbox.
		return reg, true
	}
	if !q.Withdraw(reg) {
		trace.Logf(context.Background(), traceRegion, "listener inbox=%p claimed during withdrawal", ib)
		return reg, true
	}
	return Registration[T]{}, false
}

// Withdraw withdraws a listener's registration and reports whether it did:
// false when a sender claimed it first, so its recipient receives (or
// received) all the same. A registration that was taken earlier, or the zero
// Registration, withdraws nothing.
//
// The withdrawal abandons before it unlinks. The sender that claims a
// listener reclaims it, so once the abandon loses, the inbox may already be
// reused here or in another queue, and Withdraw does not touch it again. The
// generation the registration carries makes a late Withdraw fail even on a
// reused inbox: both ends of a listener's registration bump it.
func (q *inboxOnlyQueue[T, C, CT]) Withdraw(reg Registration[T]) bool {
	ib := reg.ib
	if ib == nil || !ib.abandon(reg.gen) {
		return false
	}
	// Won: the generation bump fails any sender that unlinked it but has not
	// claimed. Leave the collection (a no-op if such a sender unlinked it) and
	// reclaim.
	var ct CT
	ct.Remove(&q.emptyInboxes, ib)
	q.reclaimInbox(ib)
	return true
}

func (q *inboxOnlyQueue[T, C, CT]) PopFront(ctx context.Context, ib *inbox[T], processFn ProcessValueFunc[T]) error {
	var err error
	if late, ok := q.PopFrontFunc(ib, func() bool { return true }, func(ib *inbox[T]) {
		err = basicInboxOnlyPopSelect(ctx, ib, processFn)
	}); ok {
		processFn(late)
		return nil
	}
	return err
}

// inboxList is the collection of waiting receiver inboxes: a mutex-protected
// intrusive list (the inbox carries its own links) with an atomic empty flag.
// Receivers link at the back; the trait picks the end a sender takes from. A
// receiver that gives up unlinks its own inbox in constant time, so the list
// holds live registrations only.
type inboxList[T any] struct {
	mu      sync.Mutex
	waiting dll.List[*inbox[T]]
	empty   atomic.Bool // lock-free empty check
}

func (l *inboxList[T]) init() { l.empty.Store(true) }

func (l *inboxList[T]) push(ib *inbox[T]) {
	l.mu.Lock()
	l.waiting.PushBack(ib)
	l.empty.Store(false)
	l.mu.Unlock()
}

// take unlinks the first waiting inbox in pick's order and returns it with
// its registration's generation. A linked inbox that is not waiting belongs
// to a listener's withdrawal, which abandons before it unlinks: take unlinks
// it and goes on, since its generation is already the next registration's. An
// inbox found waiting leaves that state only by a claim, which its unlinker
// alone can make, or by an abandon, which bumps the generation.
func (l *inboxList[T]) take(pick func(*dll.List[*inbox[T]]) *inbox[T]) (*inbox[T], uint64, bool) {
	// Fast path: check if empty without acquiring lock
	if l.empty.Load() {
		return nil, 0, false
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	for ib := pick(&l.waiting); ib != nil; ib = pick(&l.waiting) {
		l.unlink(ib)
		if gen, s := ib.loadState(); s == inboxWaiting {
			return ib, gen, true
		}
	}
	return nil, 0, false
}

func (l *inboxList[T]) remove(ib *inbox[T]) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !ib.Linked() {
		return false
	}
	l.unlink(ib)
	return true
}

// unlink removes ib under l.mu.
func (l *inboxList[T]) unlink(ib *inbox[T]) {
	l.waiting.Remove(ib)
	if l.waiting.Front() == nil {
		l.empty.Store(true)
	}
}

// inboxQueueTrait gives FIFO receiver selection: the receiver that has been
// waiting longest gets the next item.
type inboxQueueTrait[T any] struct{}

func (inboxQueueTrait[T]) Init(l *inboxList[T])                      { l.init() }
func (inboxQueueTrait[T]) Push(l *inboxList[T], ib *inbox[T])        { l.push(ib) }
func (inboxQueueTrait[T]) Remove(l *inboxList[T], ib *inbox[T]) bool { return l.remove(ib) }
func (inboxQueueTrait[T]) Empty(l *inboxList[T]) bool                { return l.empty.Load() }

func (inboxQueueTrait[T]) TryPop(l *inboxList[T]) (*inbox[T], uint64, bool) {
	return l.take((*dll.List[*inbox[T]]).Front)
}
