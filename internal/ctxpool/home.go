// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package ctxpool

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/petenewcomb/streampool/internal/gomaxprocs"
)

// home stands for one Done channel that user code got from children, and keeps
// those children for reuse.
//
// If the context package does not find its own context behind a child, because
// a user context hides Value, it starts a goroutine that calls Done and, when
// the channel closes, Err, at any time after the child's extent. It panics if
// that Err is nil. So a child whose Done was called is borrowed again only
// where its Done channel is the same one, and never after the channel closed.
type home[T any] struct {
	// Context has the Done channel. For a root's own cancel context, cancel
	// cancels it; otherwise it is the user's, and cancel is nil.
	context.Context //nolint:containedctx // stands for its Done channel
	cancel          context.CancelCauseFunc

	// idle holds the children, under mu, until a contended home changes to
	// hot for good: after GOMAXPROCS failed TryLocks, the transfers of the
	// lock's cache line have cost as much as a sync.Pool's slots do.
	mu        sync.Mutex
	idle      *child[T] // a stack, linked by next
	contended atomic.Int32
	hot       atomic.Pointer[sync.Pool]
	some      atomic.Bool // idle or hot may hold a child
}

// homeKey is the key of a user's Done channel in homes.
type homeKey[T any] struct{ done <-chan struct{} }

var (
	homes     sync.Map     // homeKey[T] -> *home[T], until the channel closes
	homeCount atomic.Int64 // the entries of homes
)

// homeOf returns the home of the Done channel of ctx, which the context package
// knows, and makes it if there is none.
func homeOf[T any](ctx context.Context) *home[T] {
	key := homeKey[T]{ctx.Done()}
	if h, ok := homes.Load(key); ok {
		return h.(*home[T])
	}
	h := &home[T]{Context: ctx.Value(packageKey).(context.Context)}
	if h.closed() {
		return h // keeps no child
	}
	v, loaded := homes.LoadOrStore(key, h)
	if !loaded {
		homeCount.Add(1)
		context.AfterFunc(h.Context, func() { //nolint:contextcheck // h stands for ctx
			homes.Delete(key)
			homeCount.Add(-1)
		})
	}
	return v.(*home[T])
}

// findHome returns the home of done, or nil if there is none.
func findHome[T any](done <-chan struct{}) *home[T] {
	if done == nil || homeCount.Load() == 0 {
		return nil
	}
	if h, ok := homes.Load(homeKey[T]{done}); ok {
		return h.(*home[T])
	}
	return nil
}

func (h *home[T]) closed() bool {
	select {
	case <-h.Done():
		return true
	default:
		return false
	}
}

// get returns an idle child, or nil.
func (h *home[T]) get() *child[T] {
	if h == nil || !h.some.Load() {
		return nil
	}
	if hot := h.lock(); hot != nil {
		c, _ := hot.Get().(*child[T])
		return c
	}
	defer h.mu.Unlock()
	c := h.idle
	if c == nil {
		return nil
	}
	h.idle, c.next = c.next, nil
	if h.idle == nil {
		h.some.Store(false)
	}
	return c
}

// put takes a child that is idle. A closed home leaves it to the collector.
func (h *home[T]) put(c *child[T]) {
	if h.closed() {
		return
	}
	if hot := h.lock(); hot != nil {
		hot.Put(c)
		return
	}
	defer h.mu.Unlock()
	if h.idle == nil {
		h.some.Store(true)
	}
	c.next, h.idle = h.idle, c
}

// lock takes mu for idle, or returns the sync.Pool that replaced it.
func (h *home[T]) lock() *sync.Pool {
	if hot := h.hot.Load(); hot != nil {
		return hot
	}
	if !h.mu.TryLock() {
		if int(h.contended.Add(1)) >= gomaxprocs.Current() {
			h.hot.CompareAndSwap(nil, new(sync.Pool))
		}
		h.mu.Lock()
	}
	hot := h.hot.Load()
	if hot == nil {
		return nil
	}
	for c := h.idle; c != nil; c = h.idle {
		h.idle, c.next = c.next, nil
		hot.Put(c)
	}
	h.some.Store(true)
	h.mu.Unlock()
	return hot
}
