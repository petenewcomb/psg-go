// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package omnipool

import (
	"sync"
)

// Global pools for all types
var pools sync.Map // map[reflect.Type] to *Pool[T], *RefCountedPool[T], *ChanPool[T], ...

// basePool is the plumbing every omnipool engine shares: the sync.Pool itself, how to make a
// fresh object (maker), and how to clear one before reuse (resetter). It is parameterized over
// the OBJECT type O — the pointer a consumer holds (*T for the reflection front-ends, the trait's
// P for the traited ones) — and is resolved ONCE per type in the builder; the engine
// never re-detects capabilities, it just runs the ops.
//
// It exposes no lifecycle of its own. Reference counting is a property of the POOL TYPE, not a
// capability discovered per object: [plainPool] and [RefCountedPool] each define the Get/Release
// pair their own discipline requires, so no path ever has to ask at run time whether the object
// in hand is counted.
type basePool[O comparable] struct {
	pool      sync.Pool
	newObject maker[O]
	reset     resetter[O]
}

// maker constructs a fresh, fully-initialized object. Called only on a pool miss.
type maker[O any] func() O

// resetter clears an object's payload before it returns to the pool. For a reference-counted
// type it must clear field-wise and never touch the counter (a wholesale zero would destroy the
// generation); for a plain type it may zero wholesale.
type resetter[O any] func(O)

// take returns a pooled object, creating one via the maker on a miss. It arms nothing; each
// engine's Get applies whatever its own discipline requires.
func (p *basePool[O]) take() O {
	if pooled := p.pool.Get(); pooled != nil {
		return pooled.(O)
	}
	return p.newObject()
}

// recycle clears obj and returns it to the pool.
func (p *basePool[O]) recycle(obj O) {
	p.reset(obj)
	// obj is always a pointer type (*T, or a pointer P), so this never boxes.
	p.pool.Put(obj) //nolint:staticcheck // SA6002: O is always pointer-like; see basePool doc
}

// ─────────────────────────────────────────────────────────────────────────────
// plainPool — the engine for types with no reference counting.
// ─────────────────────────────────────────────────────────────────────────────

// plainPool is the engine behind [Pool] and [TraitedPool]. Its objects have exactly one holder,
// so Release always recycles.
type plainPool[O comparable] struct {
	basePool[O]
}

// Get retrieves an object from the pool, creating one on a miss.
func (p *plainPool[O]) Get() O {
	return p.take()
}

// Release recycles obj — reset (made ready to reuse via the Resetter) and returned to the pool.
// It is safe to call with a nil object, which is a no-op (false). The bool mirrors the
// reference-counted engine's report so callers can share code; here it is true for any non-nil
// object.
//
// A true return means obj is GONE: it has been reset and returned to the pool, and a concurrent
// Get may already have reused it — so after a true return the caller must never read or write
// obj again.
func (p *plainPool[O]) Release(obj O) (recycled bool) {
	var zero O
	if obj == zero {
		return false
	}
	p.recycle(obj)
	return true
}

// ─────────────────────────────────────────────────────────────────────────────
// RefCountedPool — the pool for reference-counted types.
// ─────────────────────────────────────────────────────────────────────────────

// RefCountedPool is the pool for a reference-counted type: Get arms the owner reference and
// Release recycles only on the last one. BOTH builders produce this one type — [ForRefCounted],
// which resolves the object's lifecycle by reflection, and [ForRefCountedTrait], which takes it
// from a trait — so a signature written against it accepts either, which is what lets
// [AtomicRef]'s operations serve both worlds with one parameter.
//
// Its object type is *T rather than an arbitrary comparable, unlike the plain [TraitedPool]:
// reference counting already requires it, since a counter must live IN the object and
// [RefCounted]'s accessor has a pointer receiver.
type RefCountedPool[T any] struct {
	basePool[*T]
	findRefCounter refCounterFinder[*T]
}

// refCounterFinder locates an object's counter — the resolved-once strategy the pool drives,
// reaching it either through the object's own RefCount() accessor or through a trait.
type refCounterFinder[O any] func(O) RefCounter

// Get retrieves an object from the pool, creating one on a miss, and arms its owner reference.
func (p *RefCountedPool[T]) Get() *T {
	obj := p.take()
	p.findRefCounter(obj).activate()
	return obj
}

// AddRef takes an additional strong reference to a live object. The pool-mediated form works
// even when the object exposes its counter only through a trait; a type that exposes the counter
// directly may equivalently call obj.RefCount().AddRef().
func (p *RefCountedPool[T]) AddRef(obj *T) {
	p.findRefCounter(obj).AddRef()
}

// tryAddRef takes an additional strong reference only if obj still has one, reporting success —
// the fallible pin for a caller that reached obj without holding a reference of its own. See
// [StrongRefCounter.TryAddRef]; [AtomicRef.LoadAndRef] is its principal user. Unexported: a
// free-floating pin on a pointer of unknown liveness can land on a recycled stranger, which is
// exactly the hazard [AtomicRef.LoadAndRef] exists to close — external callers go through it (or
// hold a lock that pins identity and use the counter's own TryAddRef).
func (p *RefCountedPool[T]) tryAddRef(obj *T) bool {
	return p.findRefCounter(obj).TryAddRef()
}

// NewWeakRef mints a [WeakRef] to obj by locating its counter through the pool — the fallback
// when only the pool is at hand. It panics if the object holds a [StrongRefCounter], which
// cannot back a weak reference; the free [NewWeakRef] and [NewTraitedWeakRef] mint the same
// capture.
func (p *RefCountedPool[T]) NewWeakRef(obj *T) WeakRef[*T] {
	wrc := weakRefCounterOf(p.findRefCounter(obj))
	return WeakRef[*T]{p: obj, wrc: wrc, gen: wrc.loadGen()}
}

// Release drops one reference to obj and recycles it — reset (made ready to reuse via the
// Resetter) and returned to the pool — only when that was the last reference, reporting whether
// this call recycled it. Release is safe to call with a nil object, which is a no-op (false).
//
// A true return means obj is GONE: it has been reset and returned to the pool, and a concurrent
// Get may already have reused it — so after a true return the caller must never read or write
// obj again. The recycled report exists so a caller unwinding a linked structure can cascade
// ITERATIVELY: drop one node, and only if it recycled move to the next. That next link (and
// anything else the caller needs post-Release) MUST be copied out of obj BEFORE the call, since
// Reset may have cleared it (see the streampool unrefMeta / node-chain walks).
func (p *RefCountedPool[T]) Release(obj *T) (recycled bool) {
	if obj == nil {
		return false
	}
	if p.findRefCounter(obj).release() {
		p.recycle(obj)
		return true
	}
	return false
}
