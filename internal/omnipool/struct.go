// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

// Package omnipool provides a generic object pool implementation that automatically
// manages sync.Pool instances for different types using reflection.
//
// # Usage
//
// For best performance, get a pool reference once and reuse it:
//
//	nodePool := omnipool.For[node[T]]()
//	for i := 0; i < n; i++ {
//		obj := nodePool.Get()      // returns *node[T]
//		// ... use obj ...
//		nodePool.Release(obj)      // resets/zeros obj automatically
//	}
//
// # Choosing a pool
//
// Whether a type is reference-counted is a property of its POOL, chosen once at construction
// rather than discovered per object:
//
//   - [For] / [ForTrait] build a plain pool: one holder, and every Release recycles.
//   - [ForRefCounted] / [ForRefCountedTrait] build a [RefCountedPool]: Get arms the owner
//     reference, AddRef clones one, and Release recycles only on the last.
//
// A type exposing an omnipool counter (see [RefCounted]) belongs to the second pair; each
// builder rejects the other's types, so the choice cannot be made by accident. The Trait
// builders take the object's lifecycle from a trait instead of by reflection, which lets an
// exported type be pooled without exporting Make, Reset, or its counter.
//
// # Object Lifecycle
//
// Objects retrieved from pools are guaranteed to be in a clean state:
// - If the type implements Resetter, Reset() is called on recycle
// - If the type implements Initer, Init() is called when creating new objects
// - Otherwise, a plain type is zeroed using *obj = *new(T) on recycle
//
// # Recommendations for Complex Types
//
// For channels, slices, maps, and other types with important behavioral
// characteristics (buffer sizes, capacities, etc.), wrap them in use-case
// specific types rather than pooling the raw types directly:
//
//	// Good: Predictable behavior, same buffer size
//	type WorkChannel struct {
//		ch chan Work  // always buffered to 100
//	}
//	func (w *WorkChannel) Reset() { /* drain and reset */ }
//
//	// Avoid: Unpredictable buffer sizes
//	omnipool.For[chan Work]()  // might get buffered or unbuffered channels
//
// This ensures pooled objects have consistent performance characteristics.
package omnipool

import (
	"reflect"
)

// Initer defines the interface for objects that need initialization after creation.
type Initer interface {
	Init()
}

// RefCounted is the single accessor interface a reference-counted type exposes: it returns a
// [RefCounter]. It is a PURE accessor — Reset is orthogonal (provided by the object for the
// reflection front-ends, or by the trait for the traited ones), so it is not bundled here. Only
// *T — never T — satisfies it (the accessor has a pointer receiver). A foreign type satisfies it
// by embedding or holding an omnipool counter, never by reimplementing the sealed lifecycle.
// Whether the object can back a [WeakRef] is discovered by asserting the returned RefCounter to
// *[WeakRefCounter], not by a separate accessor.
//
// Implementing it selects the pool: a type that does must be pooled with [ForRefCounted], one
// that does not with [For]. Each builder rejects the other's types, so the choice cannot be made
// by accident.
type RefCounted interface {
	RefCount() RefCounter
}

type Copier[T any] interface {
	CopyFrom(T)
}

// Resetter defines the interface for objects that can reset themselves
// to a clean state for reuse.
type Resetter interface {
	Reset()
}

// Pool is the reflection front-end for a plain (non-reference-counted) type: a type-safe
// [plainPool] over *T that detects T's capabilities (Initer, Resetter, Copier) by reflection. It
// adds the value-typed [Pool.Clone] convenience, which the object-typed engine cannot express.
type Pool[T any] struct {
	plainPool[*T]
	// copier performs Clone's value copy.
	copier copier[T]
}

// copier copies a value into a freshly-obtained object for [Pool.Clone].
type copier[T any] func(dst *T, src T)

// For returns the shared plain pool for type T. Multiple calls with the same type return the
// same pool instance, enabling efficient sharing across different parts of the application. It
// panics if *T is [RefCounted] — such a type belongs to [ForRefCounted], and pooling it here
// would silently skip reference counting altogether.
func For[T any]() *Pool[T] {
	typ := reflect.TypeFor[*T]()
	if p, ok := pools.Load(typ); ok {
		pool, ok := p.(*Pool[T])
		if !ok {
			panic("omnipool: " + typ.String() + " is reference-counted; use ForRefCounted")
		}
		return pool
	}
	if typ.Implements(reflect.TypeFor[RefCounted]()) {
		panic("omnipool: " + typ.String() + " is reference-counted; use ForRefCounted")
	}
	pool := &Pool[T]{
		plainPool: plainPool[*T]{
			basePool: basePool[*T]{
				newObject: resolveMaker[T](typ),
				reset:     resolvePlainResetter[T](typ),
			},
		},
		copier: resolveCopier[T](typ),
	}
	actual, _ := pools.LoadOrStore(typ, pool)
	return actual.(*Pool[T])
}

// ForRefCounted returns the shared [RefCountedPool] for type T, resolving its lifecycle by
// reflection. It panics if *T is not [RefCounted], or if it provides no Reset — a counted object
// must be cleared field-wise, since byte-zeroing it would destroy its counter. For a type whose
// counter is reached through a trait instead, use [ForRefCountedTrait].
func ForRefCounted[T any]() *RefCountedPool[T] {
	typ := reflect.TypeFor[*T]()
	if p, ok := pools.Load(typ); ok {
		pool, ok := p.(*RefCountedPool[T])
		if !ok {
			panic("omnipool: " + typ.String() + " is not reference-counted; use For")
		}
		return pool
	}
	if !typ.Implements(reflect.TypeFor[RefCounted]()) {
		panic("omnipool: " + typ.String() + " is not reference-counted; use For")
	}
	pool := &RefCountedPool[T]{
		basePool: basePool[*T]{
			newObject: resolveMaker[T](typ),
			reset:     resolveRefCountedResetter[T](typ),
		},
		findRefCounter: func(obj *T) RefCounter { return any(obj).(RefCounted).RefCount() },
	}
	actual, _ := pools.LoadOrStore(typ, pool)
	return actual.(*RefCountedPool[T])
}

// Clone gets an object from the pool and copies value into it — the common Get + assignment
// pattern.
func (p *Pool[T]) Clone(value T) *T {
	obj := p.Get()
	p.copier(obj, value)
	return obj
}

func resolveMaker[T any](typ reflect.Type) maker[*T] {
	if typ.Implements(reflect.TypeFor[Initer]()) {
		return func() *T {
			obj := new(T)
			any(obj).(Initer).Init()
			return obj
		}
	}
	return func() *T {
		return new(T)
	}
}

func resolveCopier[T any](typ reflect.Type) copier[T] {
	if typ.Implements(reflect.TypeFor[Copier[T]]()) {
		return func(obj *T, value T) {
			any(obj).(Copier[T]).CopyFrom(value)
		}
	}
	return func(obj *T, value T) {
		*obj = value
	}
}

func resolvePlainResetter[T any](typ reflect.Type) resetter[*T] {
	if typ.Implements(reflect.TypeFor[Resetter]()) {
		return func(obj *T) {
			any(obj).(Resetter).Reset()
		}
	}
	return func(obj *T) {
		*obj = *new(T)
	}
}

// resolveRefCountedResetter requires a Reset: a counted object must be cleared field-wise,
// because byte-zeroing it would destroy the counter's generation.
func resolveRefCountedResetter[T any](typ reflect.Type) resetter[*T] {
	if !typ.Implements(reflect.TypeFor[Resetter]()) {
		panic("omnipool: reference-counted type " + typ.String() + " does not provide Reset()")
	}
	return func(obj *T) {
		any(obj).(Resetter).Reset()
	}
}

// Get is a package-level convenience function that gets a plain pool and retrieves an object.
// For better performance, store and reuse a pool returned by [For]. Reference-counted types have
// no such shortcut: their callers hold the pool anyway, for AddRef and Release.
func Get[T any]() *T {
	pool := For[T]()
	return pool.Get()
}

// Clone is a package-level convenience function that gets a plain pool and clones a value.
// For better performance, store and reuse a pool returned by [For].
func Clone[T any](value T) *T {
	pool := For[T]()
	return pool.Clone(value)
}

// Release is a package-level convenience function that gets a plain pool and releases an object.
// For better performance, store and reuse a pool returned by [For].
func Release[T any](obj *T) (recycled bool) {
	pool := For[T]()
	return pool.Release(obj)
}
