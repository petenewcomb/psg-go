// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package omnipool

import (
	"sync/atomic"
)

// AtomicRef is an atomic pointer field that OWNS a reference to whatever it points at: while the
// slot holds an object, one of that object's references belongs to the slot. StoreAndRef and Adopt
// establish that ownership, Take and Clear give it up, and [AtomicRef.LoadAndRef] hands out an
// additional reference the caller must release.
//
// It exists because Go has no atomic load-and-reference: between reading a pointer out of a
// shared field and taking a reference on what it names, the object can lose its last reference,
// recycle, and be handed out again as an unrelated object at the same address. A plain load is
// therefore only safe where nothing releases concurrently — a condition that holds when every
// holder keeps its reference for its own lifetime, and fails as soon as anything releases early.
// LoadAndRef closes that window: it pins the target, then re-reads the slot to confirm the pin landed
// on the object the slot actually holds, and retries until it does.
//
// The ownership invariant is what makes the confirmation a LIVENESS PROOF rather than a
// heuristic: if the re-read still sees the same pointer, the slot never released it, so its
// reference stood throughout and the object cannot have recycled in between. No argument about
// pointer reuse is needed, and none about the order in which other parties publish their state.
// The contract is therefore exactly "a reference to the slot's current target" — LoadAndRef does not
// promise the object anyone saw a moment ago, only the one the slot holds now.
//
// The one precondition is TYPE STABILITY, which pooling supplies: LoadAndRef may dereference the
// counter of an object that has already recycled, and that is harmless only because a recycled
// object is still an object of the same type, returned to its pool rather than to the allocator.
//
// The zero value is an empty slot, ready to use. It is not copyable — it carries an atomic — and
// it holds no pool: every operation that needs one takes it as a parameter, which keeps the slot
// one word wide, the same as the bare pointer it replaces. Pass the pool the object was obtained
// from; the type system admits a pool built by either reference-counted builder, since both
// front-ends denote one engine.
//
// AtomicRef deliberately has no Reset: it is always a field of some other pooled object, never
// pooled itself, so the "still bound at recycle" assertion belongs in the enclosing type's Reset,
// where [AtomicRef.Empty] reads it without disturbing anything. An enclosing type that unwinds a
// CHAIN must use [AtomicRef.Take] there instead of Clear, so the cascade stays iterative rather
// than recursing through Release (see the [refCountedPool.Release] contract).
type AtomicRef[T any] struct {
	p atomic.Pointer[T]
}

// LoadAndRef returns the slot's current target along with a new reference to it, which the caller must
// release when done, or nil if the slot is empty. It never returns an object that has begun
// recycling.
//
// It loops until a pin lands on a target the slot still holds. Each retry follows a genuine
// change to the slot, because a failure means either that the target had already lost its last
// reference — which under this type's ownership invariant can only happen after the slot let it
// go — or that the re-read saw a different pointer. Callers whose slots move monotonically (a
// parent edge that only ever travels upward, say) get termination for free.
func (r *AtomicRef[T]) LoadAndRef(pool *RefCountedPool[T]) *T {
	for {
		obj := r.p.Load()
		if obj == nil {
			return nil
		}
		if pool.tryAddRef(obj) {
			if r.p.Load() == obj {
				return obj
			}
			// Pinned something the slot no longer holds — possibly a different object
			// occupying recycled memory. Drop it and look again.
			pool.Release(obj)
		}
	}
}

// StoreAndRef points the slot at obj, taking the slot's own reference on it and releasing whatever the
// slot held before. The caller must hold a live reference to obj for the duration of the call —
// that is what the slot's reference is cloned from — and keeps that reference afterward. To hand
// the caller's own reference over instead, use [AtomicRef.Adopt].
//
// The new reference is taken BEFORE the slot is published, so the slot never points at something
// it does not own, which is what lets a concurrent LoadAndRef treat a matching re-read as proof of
// liveness.
func (r *AtomicRef[T]) StoreAndRef(pool *RefCountedPool[T], obj *T) {
	if obj != nil {
		pool.AddRef(obj)
	}
	pool.Release(r.p.Swap(obj))
}

// Adopt points the slot at obj by TAKING OVER a reference the caller already holds, and releases
// whatever the slot held before. The caller must not release obj afterward — the slot owns that
// reference now. It is the inverse of [AtomicRef.Take].
func (r *AtomicRef[T]) Adopt(pool *RefCountedPool[T], obj *T) {
	pool.Release(r.p.Swap(obj))
}

// Take empties the slot and hands its reference to the caller, who becomes responsible for
// releasing it; it returns nil if the slot was already empty. Nothing is released here, which is
// what makes it the right operation for unwinding a chain: copy the next link out with Take,
// then release the object holding it, and the cascade stays a loop instead of recursing through
// Release. It needs no pool because it moves a reference rather than creating or destroying one.
func (r *AtomicRef[T]) Take() *T {
	return r.p.Swap(nil)
}

// Clear empties the slot and releases the reference it held, if any.
func (r *AtomicRef[T]) Clear(pool *RefCountedPool[T]) {
	pool.Release(r.Take())
}

// Empty reports whether the slot currently holds nothing. It takes no reference and makes no
// promise about a non-empty slot's target, which another goroutine may replace at any moment; it
// is meant for single-owner moments such as an enclosing type's Reset assertion.
func (r *AtomicRef[T]) Empty() bool {
	return r.p.Load() == nil
}
