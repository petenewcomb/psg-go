// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package omnipool

import (
	"reflect"
)

// A traited pool is driven by a trait — an external value that supplies the object's lifecycle
// operations, keeping the pooled type's own API free of pool machinery. That is what it is for:
// an exported type can be pooled without exporting Make, Reset, or its reference counter. The
// trait's capabilities are à-la-carte, each its own interface, detected once at the builder:
//
//   - MakerTrait (required) — constructs a fresh object.
//   - ResetTrait (optional) — clears an object before reuse; absent ⇒ no reset.
//   - RefTrait (required by [ForRefCountedTrait], rejected by [ForTrait]) — locates the object's
//     counter (its [RefCounter]). The trait only POINTS at the counter; the sealed lifecycle
//     (activate/release) is driven through it. If that counter is a [WeakRefCounter] the object
//     can also back a [WeakRef] via [NewTraitedWeakRef].

// MakerTrait constructs fresh pooled objects. It is the one required trait capability.
type MakerTrait[P any] interface {
	Make() P
}

// ResetTrait clears a pooled object's payload before reuse.
type ResetTrait[P any] interface {
	Reset(P)
}

// RefTrait maps a pooled object to its counter (a [RefCounter]). It works for either counter
// kind; a [WeakRefCounter]-backed object additionally supports [NewTraitedWeakRef].
type RefTrait[P any] interface {
	RefCount(P) RefCounter
}

// RefCountedTrait is the trait constraint for [ForRefCountedTrait]: it must both construct
// objects and locate their counters. Requiring it in the type parameter is what makes the
// reference-counted traited pool a compile-time choice rather than a discovered capability.
type RefCountedTrait[P any] interface {
	MakerTrait[P]
	RefTrait[P]
}

// TraitedPool is a [plainPool] whose lifecycle is resolved from a trait rather than by reflection
// over the object's own methods. It is the same engine as [Pool]; only the builder differs. Its
// reference-counted counterpart is [RefCountedPool] itself — [ForRefCountedTrait] returns the
// very type [ForRefCounted] does, so nothing downstream has to care which builder was used.
type TraitedPool[T MakerTrait[P], P comparable] = plainPool[P]

// ForTrait returns the shared plain pool for type P as built by trait type T. Multiple calls
// with the same types T, P return the same pool instance, enabling efficient sharing across
// different parts of the application. The trait parameter is used only for type inference; its
// value is ignored. It panics if the trait is a [RefTrait] — that trait belongs to
// [ForRefCountedTrait], and pooling its objects here would silently skip reference counting.
func ForTrait[T MakerTrait[P], P comparable](trait T) *TraitedPool[T, P] {
	typ := reflect.TypeFor[T]()
	if p, ok := pools.Load(typ); ok {
		pool, ok := p.(*TraitedPool[T, P])
		if !ok {
			panic("omnipool: " + typ.String() + " is reference-counted; use ForRefCountedTrait")
		}
		return pool
	}
	if _, ok := any(trait).(RefTrait[P]); ok {
		panic("omnipool: " + typ.String() + " is reference-counted; use ForRefCountedTrait")
	}
	pool := &plainPool[P]{
		basePool: basePool[P]{
			newObject: func() P { return trait.Make() },
			reset:     resolveTraitResetter[T, P](trait),
		},
	}
	actual, _ := pools.LoadOrStore(typ, pool)
	return actual.(*TraitedPool[T, P])
}

// ForRefCountedTrait returns the shared [RefCountedPool] for type *E as built by trait type T,
// whose Get arms the owner reference and whose Release recycles only on the last one. The trait
// parameter is used only for type inference; its value is ignored.
//
// The object type is *E rather than an arbitrary comparable — see [RefCountedPool] for why
// reference counting requires that anyway — and naming it is what lets this return the same type
// [ForRefCounted] does.
func ForRefCountedTrait[T RefCountedTrait[*E], E any](trait T) *RefCountedPool[E] {
	typ := reflect.TypeFor[T]()
	if p, ok := pools.Load(typ); ok {
		return p.(*RefCountedPool[E])
	}
	pool := &RefCountedPool[E]{
		basePool: basePool[*E]{
			newObject: func() *E { return trait.Make() },
			reset:     resolveTraitResetter[T, *E](trait),
		},
		findRefCounter: func(obj *E) RefCounter { return trait.RefCount(obj) },
	}
	actual, _ := pools.LoadOrStore(typ, pool)
	return actual.(*RefCountedPool[E])
}

func resolveTraitResetter[T MakerTrait[P], P comparable](trait T) resetter[P] {
	if rt, ok := any(trait).(ResetTrait[P]); ok {
		return func(obj P) { rt.Reset(obj) }
	}
	return func(P) {}
}

// TraitedGet is a package-level convenience that gets a plain traited pool and retrieves an
// object. For better performance, store and reuse a pool returned by [ForTrait].
// The trait parameter is used only for type inference; its value is ignored.
func TraitedGet[T MakerTrait[P], P comparable](trait T) P {
	return ForTrait(trait).Get()
}

// TraitedRelease is a package-level convenience that gets a plain traited pool and releases an
// object. For better performance, store and reuse a pool returned by [ForTrait].
// The trait parameter is used only for type inference; its value is ignored.
func TraitedRelease[T MakerTrait[P], P comparable](trait T, obj P) (recycled bool) {
	return ForTrait(trait).Release(obj)
}

// NewTraitedWeakRef mints a [WeakRef] to obj, locating its counter through a [RefTrait] — the
// trait-managed analog of [NewWeakRef], and the pool-free way to reach a clean object that
// exposes its counter only via the trait. It panics if the object holds a [StrongRefCounter],
// which cannot back a weak reference. The trait value is used only to locate the counter; it
// carries no state.
func NewTraitedWeakRef[T RefTrait[P], P comparable](trait T, obj P) WeakRef[P] {
	wrc := weakRefCounterOf(trait.RefCount(obj))
	return WeakRef[P]{p: obj, wrc: wrc, gen: wrc.loadGen()}
}

// TraitedAddRef takes an additional strong reference to obj through a [RefTrait] — the
// trait-managed analog of obj.RefCount().AddRef(), for a clean object that exposes its counter
// only via the trait. Works for either counter kind.
func TraitedAddRef[T RefTrait[P], P comparable](trait T, obj P) {
	trait.RefCount(obj).AddRef()
}
