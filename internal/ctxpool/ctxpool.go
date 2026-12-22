// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

// Package ctxpool provides pooled contexts that each carry one value.
//
// [context.WithValue] fixes the parent of the context it makes for good, so such
// a context can be used again only under the same parent. A context of this
// package gets its parent at each borrow, so one pool serves every parent.
//
// The extent of a borrowed context is the time from [Pool.WithValue] to
// [Pool.Free]. User code can still hold the context after that: in a goroutine
// it left behind, or in the timer of a [context.WithTimeout] it never cancelled.
// While the context is idle, such a holder finds a cancelled context whose cause
// is [ErrExtentEnded]. When it is borrowed again, the holder finds the new
// borrower's context: valid, but unrelated. Every method is therefore safe to
// call at any time, from any goroutine.
//
// A context must stay borrowed until every context borrowed under it is freed.
package ctxpool

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/petenewcomb/streampool/internal/canceltree"
	"github.com/petenewcomb/streampool/internal/cerr"
	"github.com/petenewcomb/streampool/internal/omnipool"
)

// ErrExtentEnded is the cancellation cause of an idle context.
const ErrExtentEnded = cerr.Error("context used after its extent ended")

// ended is the context that every idle context forwards to.
var ended = func() context.Context {
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(ErrExtentEnded)
	return ctx
}()

// Pool lends contexts that each carry a *T.
type Pool[T any] struct {
	children *omnipool.Pool[child[T]]
}

// For returns the pool of contexts that carry a *T.
func For[T any]() Pool[T] {
	return Pool[T]{children: omnipool.For[child[T]]()}
}

// WithValue returns a context under parent that carries value, until its
// [Pool.Free]. value must not be nil.
func (p Pool[T]) WithValue(parent context.Context, value *T) context.Context {
	c := p.children.Get()
	done := parent.Done()
	if pc, ok := parent.(*child[T]); ok {
		c.top.Store(pc.topmost())
	} else {
		var lib context.Context
		if s := canceltree.Of(parent); s != nil && s.Lib() != nil {
			lib = s.Lib()
			done = lib.Done()
		}
		c.setOuter(parent, lib)
	}
	c.done.Store(done)
	c.value.Store(value)
	return c
}

// Value returns the value of the nearest context of p among ctx and its
// ancestors, or nil if there is none or it is idle.
func (p Pool[T]) Value(ctx context.Context) *T {
	c, ok := ctx.Value(childKey[T]{}).(*child[T])
	if !ok {
		return nil
	}
	return c.value.Load()
}

// Free ends the extent of ctx, which [Pool.WithValue] returned.
func (p Pool[T]) Free(ctx context.Context) {
	p.children.Release(ctx.(*child[T]))
}

// childKey is the key for which a child returns itself.
type childKey[T any] struct{}

// child is the context type of a [Pool].
type child[T any] struct {
	// value is nil while the child is idle.
	value atomic.Pointer[T]

	// done holds the parent's Done channel, or lib's, a <-chan struct{}, so that Done, and
	// Err before the cancellation, take no lock.
	done atomic.Value

	// top is the topmost of the children above this one, or nil if its parent
	// is not a child. The children between answer only childKey, so passing
	// over them changes no answer.
	top atomic.Pointer[child[T]]

	// mu guards outer and lib against a holder that calls a method while the child is
	// borrowed or freed.
	mu sync.Mutex

	// outer is the parent if that is not a child, and [ended] otherwise and
	// while this child is idle.
	outer context.Context //nolint:containedctx // the parent, for one extent

	// lib is outer's [canceltree.Source.Lib]. Done is then lib's channel, and
	// the context package registers derived contexts with lib: it must not
	// keep a child to call later, when the child can have another borrower.
	lib context.Context //nolint:containedctx // the parent's stand-in, for one extent
}

// Init implements [omnipool.Initer].
func (c *child[T]) Init() {
	c.Reset()
}

// Reset makes the child idle. It implements [omnipool.Resetter].
func (c *child[T]) Reset() {
	c.value.Store(nil)
	c.done.Store(ended.Done())
	if c.top.Swap(nil) == nil {
		c.setOuter(ended, nil)
	}
}

func (c *child[T]) setOuter(outer, lib context.Context) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.outer, c.lib = outer, lib
}

// topmost returns the child whose outer answers for c.
func (c *child[T]) topmost() *child[T] {
	if top := c.top.Load(); top != nil {
		return top
	}
	return c
}

// source returns the nearest ancestor that is not a child, and its lib.
func (c *child[T]) source() (outer, lib context.Context) {
	top := c.topmost()
	top.mu.Lock()
	defer top.mu.Unlock()
	return top.outer, top.lib
}

// Deadline implements [context.Context].
func (c *child[T]) Deadline() (time.Time, bool) {
	outer, _ := c.source()
	return outer.Deadline()
}

// Done implements [context.Context].
func (c *child[T]) Done() <-chan struct{} {
	return c.done.Load().(<-chan struct{})
}

// Err implements [context.Context].
func (c *child[T]) Err() error {
	select {
	case <-c.Done():
		outer, _ := c.source()
		return outer.Err()
	default:
		return nil
	}
}

// Value implements [context.Context].
func (c *child[T]) Value(key any) any {
	if _, ok := key.(childKey[T]); ok {
		return c
	}
	outer, lib := c.source()
	if lib != nil {
		// lib has no values, so it answers only the package's own lookup.
		if v := lib.Value(key); v != nil {
			return v
		}
	}
	return outer.Value(key)
}

// String keeps the fmt package from reading the fields.
func (c *child[T]) String() string {
	return "streampool.Context"
}
