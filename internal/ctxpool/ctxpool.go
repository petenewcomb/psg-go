// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

// Package ctxpool provides utilities for associating values with contexts
// with caching and automatic cleanup.
package ctxpool

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/petenewcomb/streampool/internal/gomaxprocs"
)

type childKeyType struct{}

var childKey childKeyType

var childPools atomic.Pointer[sync.Map] // context.Context -> *childPool
func init() {
	childPools.Store(&sync.Map{})
}

func WithValue[T any](ctx context.Context, value T) context.Context {
	// Check map first to avoid unbounded context parent chain walk unless the
	// ctx is truly new to us
	cp, ok := childPools.Load().Load(ctx)
	if !ok {
		cp = newChildPool(ctx)
	}
	return withValue[T](cp.(*childPool), value)
}

func GetValue[T any](ctx context.Context) (T, bool) {
	c := ctx.Value(childKey)
	if c == nil {
		return *new(T), false
	}
	return getValue[T](c.(*child))
}

func newChildPool(ctx context.Context) any {
	newPool := &childPool{
		parentMap: childPools.Load(),
		parentCtx: ctx,
	}
	newPool.stopMu.Lock()
	defer newPool.stopMu.Unlock()
	p, ok := newPool.parentMap.LoadOrStore(ctx, newPool)
	if !ok {
		// newPool already potentially in use by other goroutines, but only
		// this goroutine knows that it is new. If the ctx is already
		// canceled, this will immediately remove it from pools.
		newPool.stop = context.AfterFunc(ctx, newPool.remove)
	}
	return p
}

func Free(ctx context.Context) {
	c := ctx.Value(childKey)
	if c != nil {
		c.(*child).Free()
	}
}

func Clear() {
	cps := childPools.Swap(&sync.Map{})
	cps.Range(func(_ any, v any) bool {
		cp := v.(*childPool)
		cp.stopMu.Lock()
		defer cp.stopMu.Unlock()
		cp.stop()
		return true
	})
	cps.Clear()
}

// childPool is the reuse cache of child contexts under one parent ctx.
//
// The childPool struct itself is NOT pooled: it is created once per unique
// parent ctx and reused across every borrow under that ctx, so it is already a
// cold-path allocation amortized alongside the unavoidable per-parent AfterFunc
// registration + first WithValue node. Recycling it on eviction would reintroduce
// a lookup-vs-evict-vs-reuse race (a concurrent WithValue holding a stale *childPool
// pointer) that the GC lifecycle makes benign; closing it safely needs a refcount on
// the hot borrow/Free path — net negative. Left to GC.
type childPool struct {
	parentMap *sync.Map
	parentCtx context.Context //nolint:containedctx // the ancestor every child ctx derives from
	stopMu    sync.Mutex
	stop      func() bool // from context.AfterFunc
	// free is this pool's reuse cache of spent children, under freeMu. Storage is
	// per-pool (not a type-global omnipool.For) because each child's ctx is derived
	// from THIS pool's parentCtx and cannot be reused under another.
	//
	// Most parents serve one goroutine at a time, and for them a mutex and a slice
	// cost next to nothing. A parent that many goroutines share (a server's base
	// ctx) needs per-processor structure, which sync.Pool has at the price of one
	// slot per processor for each pool. The pool buys that only on evidence, by the
	// rent-or-buy rule: a failed TryLock on freeMu is one observed contended pass
	// (the rent, about one cache-line transfer), and after GOMAXPROCS of them the
	// rent paid equals the price, so the pool promotes itself to hot, once and for
	// good. Once hot is set, the first holder of freeMu moves the slice's children
	// into it, and the slice is never used again.
	freeMu    sync.Mutex
	free      []*child
	contended atomic.Int32 // failed TryLock calls on freeMu, until promotion
	hot       atomic.Pointer[sync.Pool]
}

// lockFree takes freeMu for the slice, or returns the sync.Pool that replaced it
// with freeMu released.
func (cp *childPool) lockFree() *sync.Pool {
	if hot := cp.hot.Load(); hot != nil {
		return hot
	}
	if !cp.freeMu.TryLock() {
		if int(cp.contended.Add(1)) >= gomaxprocs.Current() {
			cp.hot.CompareAndSwap(nil, new(sync.Pool))
		}
		cp.freeMu.Lock()
	}
	hot := cp.hot.Load()
	if hot == nil {
		return nil
	}
	for i, c := range cp.free {
		hot.Put(c)
		cp.free[i] = nil
	}
	cp.free = nil
	cp.freeMu.Unlock()
	return hot
}

func (cp *childPool) Get() *child {
	var c *child
	if hot := cp.lockFree(); hot != nil {
		c, _ = hot.Get().(*child)
	} else {
		if i := len(cp.free) - 1; i >= 0 {
			c = cp.free[i]
			cp.free[i] = nil
			cp.free = cp.free[:i]
		}
		cp.freeMu.Unlock()
	}
	if c == nil {
		c = &child{pool: cp}
		c.ctx = context.WithValue(cp.parentCtx, childKey, c)
	}
	return c
}

func (cp *childPool) remove() {
	cp.stopMu.Lock()
	defer cp.stopMu.Unlock()
	cp.stop()
	cp.parentMap.Delete(cp.parentCtx)
}

func withValue[T any](cp *childPool, v T) context.Context {
	c := cp.Get()
	c.value = v
	return c.ctx
}

// child pairs a cached value with the context that carries it and the pool
// it recycles through.
type child struct {
	pool  *childPool
	ctx   context.Context //nolint:containedctx // context stamped with the value
	value any
}

func (c *child) Free() {
	// Skip re-pooling a child whose ctx is already cancelled: its pool is being
	// (or has been) removed from the map and the child will simply be GC'd. Clear
	// the transient value first so a re-pooled child never pins it between borrows;
	// the pool back-pointer and the reusable ctx persist.
	if c.ctx.Err() == nil {
		c.value = nil
		cp := c.pool
		if hot := cp.lockFree(); hot != nil {
			hot.Put(c)
			return
		}
		cp.free = append(cp.free, c)
		cp.freeMu.Unlock()
	}
}

func getValue[T any](c *child) (T, bool) {
	v, ok := c.value.(T)
	return v, ok
}
