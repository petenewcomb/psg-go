// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package omnipool

import (
	"sync/atomic"

	"github.com/petenewcomb/atomic128-go"
)

// Reference counting comes in two counter structs, differing in which kinds of reference they
// admit:
//
//   - [StrongRefCounter] — a single 64-bit counter, for pooled types held only by strong
//     references. Cheaper: a plain signed a64 add, no atomic128, no CAS.
//   - [WeakRefCounter] — a 128-bit (generation, refs) pair, required to back a [WeakRef]. The
//     generation lets a referenceless holder discover, race-free, whether the object it
//     remembers has since been recycled and reused.
//
// A pooled type becomes reference-counted by exposing its counter through the single accessor
// [StrongRefCounter.RefCount] / [WeakRefCounter.RefCount] — embed the counter (which promotes
// the accessor) or hold it as a field and write the one-line accessor. Both accessors return a
// [RefCounter], so [RefCounted] (the interface [ForRefCounted] detects) needs only one method
// regardless of which counter a type holds. The pool drives the SEALED lifecycle
// (activate/release, unexported on RefCounter) through it, so a foreign type can opt in yet can
// never reimplement the race-critical protocol — it must hold one of omnipool's counters. When
// the generation is needed (only a [WeakRef] needs it), the RefCounter is type-asserted to
// *[WeakRefCounter].
//
// Reaching AddRef: it is exported on RefCounter, so it is reached as obj.RefCount().AddRef(); an
// embedding type also promotes AddRef() directly, but omnipool never assumes that — it only ever
// requires RefCount().

const (
	refsWord = 0 // low-order element of the (gen, refs) pair
	genWord  = 1 // high-order element of the (gen, refs) pair
)

// RefCounter is the counter a reference-counted object exposes via RefCount(). AddRef is public
// (an additional strong clone); activate/release are unexported, so only omnipool's own counters
// satisfy RefCounter — a foreign type opts in by holding one of them, never by reimplementing
// the protocol. The counter behind an object that can back a [WeakRef] is type-asserted to
// *[WeakRefCounter] when the generation is needed.
type RefCounter interface {
	AddRef()         // take an additional strong reference (the infallible strong-to-strong clone)
	TryAddRef() bool // take one only if the object still has a reference (the fallible pin)
	activate()       // Get: arm the owner reference
	release() bool   // Release: drop one reference; true ⇒ recycle now
}

// ─────────────────────────────────────────────────────────────────────────────
// StrongRefCounter — the lightweight a64 counter (no generation).
// ─────────────────────────────────────────────────────────────────────────────

// StrongRefCounter is the a64 reference counter: a single 64-bit count, for pooled types held
// only by strong references. Expose it via the [StrongRefCounter.RefCount] accessor — embed it
// (which promotes RefCount()) or hold it and return &field. Without a generation there is no way
// to detect a recycle-and-reuse across a stale reference, which is why StrongRefCounter cannot
// back a [WeakRef]; a type needing weak references uses [WeakRefCounter].
//
// The embedded atomic must not be copied, so a reference-counted type is inherently
// non-copyable. Its [Resetter] must clear payload field-wise and must NOT touch the
// StrongRefCounter.
//
// The count is SIGNED so misuse is detectable with a bare atomic add: a strong-only counter has
// no weak upgraders and thus no resurrection race to guard against (unlike [WeakRefCounter],
// whose packed gen+refs update forces a CAS), so AddRef/release each need only a single Add plus
// a sentinel check — a negative count means one release too many.
type StrongRefCounter struct {
	refs atomic.Int64
}

// RefCount returns the counter as a [RefCounter] — the [RefCounted] accessor.
func (rc *StrongRefCounter) RefCount() RefCounter { return rc }

func (rc *StrongRefCounter) activate() { rc.refs.Store(1) }

// AddRef takes an additional strong reference — the infallible strong-to-strong clone (the
// caller's existing reference pins refs >= 1, so it cannot race a recycle). Reached as
// obj.RefCount().AddRef() (an embedding type also promotes it). A post-increment value of 1
// means the count was 0, so the call has no existing reference to clone from — a misuse, caught
// rather than silently resurrect.
func (rc *StrongRefCounter) AddRef() {
	if rc.refs.Add(1) == 1 {
		panic("omnipool: AddRef on object with no outstanding reference")
	}
}

// TryAddRef takes an additional strong reference only if the object still has one (refs > 0),
// reporting success. It is the resurrection-refusing strong pin — the strong-side analog of
// [WeakRef.Get]'s weak upgrade, for a caller that holds a live pointer (typically found under an
// external lock) but must not revive an object whose last reference already dropped: such an
// object is committed to recycling, so an unconditional AddRef would resurrect it and cause a
// double-recycle. Unlike AddRef this needs a CAS: the load-then-increment must not straddle a
// concurrent drop to zero.
func (rc *StrongRefCounter) TryAddRef() bool {
	for {
		n := rc.refs.Load()
		if n <= 0 {
			return false // committed to recycle — do not resurrect
		}
		if rc.refs.CompareAndSwap(n, n+1) {
			return true
		}
	}
}

func (rc *StrongRefCounter) release() (recycled bool) {
	n := rc.refs.Add(-1)
	if n < 0 {
		panic("omnipool: Release of object with no outstanding reference")
	}
	return n == 0
}

// RefExclusive reports whether this is the only reference (refs == 1) — the strong-side
// get_mut: a true result means the caller is the sole holder and may safely mutate the object
// in place rather than copy-on-write. Meaningful only to a caller that knows no other goroutine
// can concurrently AddRef (it has established sole custody); under concurrent mutation the
// answer is stale the instant it is read.
func (rc *StrongRefCounter) RefExclusive() bool { return rc.refs.Load() == 1 }

// ─────────────────────────────────────────────────────────────────────────────
// WeakRefCounter — the generation-guarded a128 (gen, refs) pair, required by WeakRef.
// ─────────────────────────────────────────────────────────────────────────────

// WeakRefCounter is [StrongRefCounter] plus a generation, required to back a [WeakRef]. It
// carries an atomic (gen, refs) pair: refs is the object-lifetime reference count, and gen is the
// incarnation identity, bumped every time the object is recycled. A [WeakRef] captures gen so
// a referenceless holder can later attempt to reacquire and discover — race-free, in a single
// CAS — whether the object it remembers has since been reused for something else.
//
// The pair lives in one 128-bit atomic word so that the last-reference recycle bumps gen and
// zeroes refs together, atomically: a concurrent upgrade ([WeakRef.Get]) either lands its
// increment before the recycle (which then fails and retries, sees refs > 0, and does not
// recycle) or after (it reloads, sees the new gen, and fails cleanly). There is no separate
// "retired" flag — the owner's own held reference keeps refs > 0 until it is done, so recycle
// can never fire early.
//
// The embedded 128-bit atomic must not be copied, so a reference-counted type is inherently
// non-copyable. Its [Resetter] must clear payload field-wise and must NOT touch the
// WeakRefCounter — the gen must survive recycling, so counted objects are never zeroed wholesale.
type WeakRefCounter struct {
	// w is the packed (gen, refs) pair: w[refsWord] is the reference count,
	// w[genWord] is the incarnation identity. See [atomic128.Uint128].
	w atomic128.Uint128
}

// RefCount returns the counter as a [RefCounter] — the [RefCounted] accessor. A [WeakRef]
// recovers the generation-guarded operations by asserting it back to *WeakRefCounter.
func (g *WeakRefCounter) RefCount() RefCounter { return g }

// loadGen returns the current generation (for [NewWeakRef] and [WeakRef.Valid]).
func (g *WeakRefCounter) loadGen() uint64 { return g.w.Load()[genWord] }

// upgrade is the fallible weak→strong path behind [WeakRef.Get]: if the object is still the
// captured incarnation (gen matches) it increments refs and returns true; on a generation
// mismatch it touches nothing and returns false.
func (g *WeakRefCounter) upgrade(gen uint64) (ok bool) {
	for {
		w := g.w.Load()
		if w[genWord] != gen {
			// Recycled into a different incarnation (or idle in the pool at a bumped
			// generation). Touch nothing.
			return false
		}
		// A matching generation guarantees refs >= 1: recycling bumps gen and zeroes refs
		// in the same CAS, so refs can never be 0 while gen matches.
		if g.w.CompareAndSwap(w, [2]uint64{w[refsWord] + 1, w[genWord]}) {
			return true
		}
		// refs changed under us but gen still matched at load; retry.
	}
}

// activate initializes the word to hold a single reference (the caller's), preserving the
// generation across recycles: it loads the current generation and stores refs=1 alongside it.
// A freshly created object's generation is already 0, so the same load-and-store serves both
// the fresh and the reused case — no need to distinguish them. The object is single-owned at
// this point — a pooled-idle object at a bumped generation rejects every stale WeakRef.Get
// without touching the word — so a plain store is safe.
func (g *WeakRefCounter) activate() {
	g.w.Store([2]uint64{1, g.w.Load()[genWord]})
}

// AddRef takes an additional strong reference (see [StrongRefCounter.AddRef]); reached as
// obj.RefCount().AddRef().
func (g *WeakRefCounter) AddRef() {
	for {
		w := g.w.Load()
		if w[refsWord] == 0 {
			panic("omnipool: AddRef on object with no outstanding reference")
		}
		if g.w.CompareAndSwap(w, [2]uint64{w[refsWord] + 1, w[genWord]}) {
			return
		}
	}
}

// TryAddRef takes an additional strong reference only if the object still has one, reporting
// success (see [StrongRefCounter.TryAddRef] for what it is for). It ignores the generation —
// that is the difference from [WeakRefCounter.upgrade], which serves a holder that captured a
// particular incarnation, whereas this serves one that reached the object through a live edge
// and needs only to know it is not already committed to recycling.
func (g *WeakRefCounter) TryAddRef() bool {
	for {
		w := g.w.Load()
		if w[refsWord] == 0 {
			return false // committed to recycle — do not resurrect
		}
		if g.w.CompareAndSwap(w, [2]uint64{w[refsWord] + 1, w[genWord]}) {
			return true
		}
	}
}

// release drops one reference. On the last one it recycles: a single CAS bumps the generation
// and zeroes refs, after which the object is invisible to every stale weak reference and safe to
// reset and return to the pool. It reports whether this call performed the recycle.
func (g *WeakRefCounter) release() (recycled bool) {
	for {
		w := g.w.Load()
		refs := w[refsWord]
		if refs == 0 {
			panic("omnipool: Release of object with no outstanding reference")
		}
		if refs == 1 {
			if g.w.CompareAndSwap(w, [2]uint64{0, w[genWord] + 1}) {
				return true
			}
		} else {
			if g.w.CompareAndSwap(w, [2]uint64{refs - 1, w[genWord]}) {
				return false
			}
		}
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// WeakRef — a weak, generation-guarded capture (requires a WeakRefCounter).
// ─────────────────────────────────────────────────────────────────────────────

// WeakRefP is the type-parameter constraint for the free [NewWeakRef]: a [RefCounted] type that
// is additionally comparable. NewWeakRef reaches the counter through the object's own RefCount()
// accessor and asserts it to a [WeakRefCounter]; a trait-managed object that lacks the accessor
// uses [NewTraitedWeakRef], and when only a pool is at hand the pool's own NewWeakRef mints the
// same capture. The [WeakRef] type itself needs only comparable — it holds a captured counter,
// not the accessor.
type WeakRefP interface {
	comparable
	RefCounted
}

// WeakRef is a copyable, referenceless capture of an object: the object pointer, its counter,
// and the generation captured at mint. It outlives the object's recycling; [WeakRef.Get] reports
// whether the object it names is still the same incarnation. The counter is captured at mint so
// Get/Valid never re-locate it — the object need not expose an accessor, which is exactly what
// lets a trait-managed object back a WeakRef.
type WeakRef[P comparable] struct {
	p   P
	wrc *WeakRefCounter
	gen uint64
}

// Is reports whether the reference names obj — a pointer-identity comparison that does NOT
// consult the generation. It is the "synchronous / live" identity test: the caller holds obj
// live, so the reference either names that same live incarnation or a different object entirely;
// the gen guard is harmless. For a referenceless cross-lifetime test, mint a fresh WeakRef and
// compare (w == NewWeakRef(live)) so the generation participates.
func (w WeakRef[P]) Is(obj P) bool { return w.p == obj }

// Empty reports whether the reference names no object (the zero WeakRef). It says nothing about
// liveness of a bound object; use [WeakRef.Valid] for that.
func (w WeakRef[P]) Empty() bool {
	var zero P
	return w.p == zero
}

// Valid reports whether the reference names a bound object that is still the incarnation it was
// captured against (referenceless: it takes no reference, unlike [WeakRef.Get]).
func (w WeakRef[P]) Valid() bool {
	var zero P
	return w.p != zero && w.wrc.loadGen() == w.gen
}

// Get upgrades a weak reference to a strong one — the object pointer — if the object is still
// the incarnation the reference was minted against. On success the reference count is
// incremented and ok is true; on a generation mismatch nothing is touched and ok is false.
// Balance a successful Get with the pool's Release.
func (w WeakRef[P]) Get() (obj P, ok bool) {
	if w.wrc.upgrade(w.gen) {
		return w.p, true
	}
	var zero P
	return zero, false
}

// weakRefCounterOf recovers the generation-carrying counter behind a RefCounter, or panics if
// the counter is a [StrongRefCounter], which cannot back a WeakRef. It is the single point where
// that runtime check lives.
func weakRefCounterOf(rc RefCounter) *WeakRefCounter {
	wrc, ok := rc.(*WeakRefCounter)
	if !ok {
		panic("omnipool: WeakRef requires a WeakRefCounter")
	}
	return wrc
}

// NewWeakRef mints a weak reference to obj, capturing its counter through the object's own
// RefCount() accessor. It does not change the reference count. The caller should hold a live
// reference while minting (so the captured generation is meaningful), but a stale capture is
// harmless — a later [WeakRef.Get] fails. It panics if obj holds a [StrongRefCounter], which
// cannot back a WeakRef. For a trait-managed object use [NewTraitedWeakRef]; when only a pool is
// at hand, the pool's own NewWeakRef.
func NewWeakRef[P WeakRefP](obj P) WeakRef[P] {
	wrc := weakRefCounterOf(obj.RefCount())
	return WeakRef[P]{p: obj, wrc: wrc, gen: wrc.loadGen()}
}
