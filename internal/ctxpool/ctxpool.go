// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

// Package ctxpool provides pooled contexts that each carry one value.
//
// [context.WithValue] fixes the parent of the context it makes for good, so such
// a context can be used again only under the same parent. A context of this
// package gets its parent at each borrow, so one pool serves every parent.
//
// The extent of a borrowed context is the time from its borrow to its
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
	return p.borrow(parent, value, false)
}

// WithExtent is WithValue for a context with a cancellation of its own, which
// comes at its Free: what user code left waiting on its Done channel, or derived
// from it, then ends. It allocates only if user code calls Done or derives a
// context.
func (p Pool[T]) WithExtent(parent context.Context, value *T) context.Context {
	return p.borrow(parent, value, true)
}

func (p Pool[T]) borrow(parent context.Context, value *T, extent bool) context.Context {
	c := p.children.Get()
	root := c
	var up *child[T]
	var done <-chan struct{}
	if pc, ok := parent.(*child[T]); ok {
		c.top.Store(pc.topmost())
		root, up, done = pc.root.Load(), pc.root.Load(), pc.done.Load().(<-chan struct{})
	} else {
		done = parent.Done()
		if a, ok := parent.Value(childKey[T]{}).(*child[T]); ok && done != nil {
			up = a.root.Load()
			if up != nil && a.Done() == done { // parent only adds values
				root, done = up, a.done.Load().(<-chan struct{})
			}
		}
	}
	if extent {
		root = c
	}
	if root == c || c.top.Load() == nil {
		c.set(parent, extent)
	}
	c.up.Store(up)
	c.done.Store(done)
	c.root.Store(root)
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

// SourceDone returns the Done channel of [Pool.Source], and takes no lock.
func (p Pool[T]) SourceDone(ctx context.Context) <-chan struct{} {
	c, ok := ctx.Value(childKey[T]{}).(*child[T])
	if !ok {
		return ctx.Done()
	}
	return c.done.Load().(<-chan struct{})
}

// Source returns the context, not of p, whose cancellation ctx shows, for a
// waiter that must not select on ctx's own Done channel. ctx must be borrowed
// from p, or stand for such a context.
func (p Pool[T]) Source(ctx context.Context) context.Context {
	c, ok := ctx.Value(childKey[T]{}).(*child[T])
	if !ok {
		return ctx
	}
	for {
		r := c.root.Load()
		if r == nil {
			return ended
		}
		top := r.top.Load()
		if top == nil {
			return r.getOuter()
		}
		c = top
	}
}

// Cancel cancels ctx, which [Pool.WithExtent] returned, before its Free.
func (p Pool[T]) Cancel(ctx context.Context, cause error) {
	if own, ok := ctx.(*child[T]).registrar().(*ownContext); ok {
		own.cancel(cause)
	}
}

// Free ends the extent of ctx, which was borrowed from p.
func (p Pool[T]) Free(ctx context.Context) {
	p.children.Release(ctx.(*child[T]))
}

// childKey is the key for which a child returns itself.
type childKey[T any] struct{}

// child is the context type of a [Pool].
type child[T any] struct {
	// value is nil while the child is idle.
	value atomic.Pointer[T]

	// done holds the Done channel of the nearest context above that is not a
	// child, a <-chan struct{}, so that Err takes no lock before it closes.
	done atomic.Value

	// top is the topmost of the children above this one, or nil if its parent
	// is not a child. The children between answer only childKey and the context
	// package's key, so passing over them changes no other answer.
	top atomic.Pointer[child[T]]

	// root is the nearest child, itself included, that has an extent of its own
	// or whose outer brought a Done channel of its own. It is nil while the
	// child is idle. up is the root above a root, if any.
	root, up atomic.Pointer[child[T]]

	// own is a cancel context under outer, or nil until user code needs one: it
	// calls Done, or the context package registers a derived context. Only a
	// root has one: a root with an extent, or one under a Done channel that the
	// context package does not know, so that the package keeps own to call
	// later and not the child, which can have another borrower by then.
	own atomic.Pointer[ownContext]

	// direct is set at the first need of a root that has no use for own.
	direct atomic.Bool

	// mu guards outer against a holder that calls a method while the child is
	// borrowed or freed, and the choice between own and direct.
	mu sync.Mutex

	// outer is the parent of a root, and of a child whose parent is not one. It
	// is [ended] for the others and while the child is idle.
	outer  context.Context //nolint:containedctx // the parent, for one extent
	extent bool
}

type ownContext struct {
	context.Context //nolint:containedctx // lasts as long as the root's extent
	cancel          context.CancelCauseFunc
}

// Init implements [omnipool.Initer].
func (c *child[T]) Init() {
	c.Reset()
}

// Reset makes the child idle. It implements [omnipool.Resetter].
func (c *child[T]) Reset() {
	c.value.Store(nil)
	c.done.Store(ended.Done())
	c.up.Store(nil)
	isRoot := c.root.Swap(nil) == c
	if c.top.Swap(nil) != nil && !isRoot {
		return
	}
	c.set(ended, false)
	if own := c.own.Swap(nil); own != nil {
		own.cancel(ErrExtentEnded)
	}
}

func (c *child[T]) set(outer context.Context, extent bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.outer, c.extent = outer, extent
	c.direct.Store(false)
}

func (c *child[T]) getOuter() context.Context {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.outer
}

// topmost returns the child whose outer answers for c.
func (c *child[T]) topmost() *child[T] {
	if top := c.top.Load(); top != nil {
		return top
	}
	return c
}

// registrar returns the context whose Done channel c shows to user code, and
// with which the context package registers what derives from c.
func (c *child[T]) registrar() context.Context {
	r := c.root.Load()
	if r == nil {
		return ended
	}
	if own := r.own.Load(); own != nil {
		return own
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if own := r.own.Load(); own != nil {
		return own
	}
	if r.outer == ended || r.direct.Load() {
		return r.outer
	}
	if !r.extent && known(r.outer) {
		r.direct.Store(true)
		return r.outer
	}
	own := &ownContext{}
	own.Context, own.cancel = context.WithCancelCause(r.outer)
	r.own.Store(own)
	return own
}

// packageKey is the context package's key for its own lookup.
var packageKey = func() any {
	p := &keyProbe{Context: ended, done: make(chan struct{})}
	_, cancel := context.WithCancel(p)
	cancel()
	if p.key == nil {
		panic("ctxpool: the context package asked for no key")
	}
	return p.key
}()

type keyProbe struct {
	context.Context //nolint:containedctx // answers the lookup
	done            chan struct{}
	key             any
}

func (p *keyProbe) Done() <-chan struct{} { return p.done }
func (p *keyProbe) Err() error            { return nil }
func (p *keyProbe) Value(key any) any {
	if p.key == nil {
		p.key = key
	}
	return nil
}

// known reports whether ctx's Done channel is nil or one of the context package's.
func known(ctx context.Context) bool {
	done := ctx.Done()
	if done == nil {
		return true
	}
	owner, ok := ctx.Value(packageKey).(context.Context)
	return ok && owner.Done() == done
}

// Deadline implements [context.Context].
func (c *child[T]) Deadline() (time.Time, bool) {
	return c.topmost().getOuter().Deadline()
}

// Done implements [context.Context].
func (c *child[T]) Done() <-chan struct{} {
	if r := c.root.Load(); r != nil && r.direct.Load() {
		return c.done.Load().(<-chan struct{})
	}
	return c.registrar().Done()
}

// Err implements [context.Context].
func (c *child[T]) Err() error {
	r := c.root.Load()
	if r == nil {
		return ended.Err()
	}
	select {
	case <-c.done.Load().(<-chan struct{}):
		return c.topmost().getOuter().Err()
	default:
	}
	for ; r != nil; r = r.up.Load() {
		if own := r.own.Load(); own != nil {
			return own.Err()
		}
	}
	return nil
}

// Value implements [context.Context].
func (c *child[T]) Value(key any) any {
	if _, ok := key.(childKey[T]); ok {
		return c
	}
	if key == packageKey {
		return c.registrar().Value(key)
	}
	return c.topmost().getOuter().Value(key)
}

// String keeps the fmt package from reading the fields.
func (c *child[T]) String() string {
	return "streampool.Context"
}
