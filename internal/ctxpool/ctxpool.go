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
// borrower's context: valid, but unrelated. A context whose Done was called is
// different: it shows the same Done channel while it is idle, and is borrowed
// again only under that channel. Every method is therefore safe to call at any
// time, from any goroutine.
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

// ErrExtentEnded is the cancellation cause of an idle context, and of a context
// from [Pool.WithExtent] at its Free.
const ErrExtentEnded = cerr.Error("context used after its extent ended")

// ended is the context that an idle context forwards to, if it has no home.
var ended = func() context.Context {
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(ErrExtentEnded)
	return ctx
}()

// Reuse says whether a freed context is lent again. With the race detector it is
// not, so code that uses a context after its extent always finds it idle: tests
// then report that mistake every time. Set it before the first borrow.
var Reuse = !raceEnabled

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
	var top, root, up *child[T]
	var done <-chan struct{}
	if pc, ok := parent.(*child[T]); ok {
		top, root, done = pc.topmost(), pc.root.Load(), pc.done.Load().(<-chan struct{})
		up = root
	} else {
		done = parent.Done()
		if a, ok := parent.Value(childKey[T]{}).(*child[T]); ok && done != nil {
			if r := a.root.Load(); r != nil && a.Done() == done { // parent only adds values
				up, root, done = r, r, a.done.Load().(<-chan struct{})
			}
		}
	}
	// A child that has a home is borrowed only where the Done channel is the same.
	var h *home[T]
	switch {
	case extent:
	case root != nil:
		h = root.shown.Load()
	default:
		h = findHome[T](done)
	}
	c := h.get()
	if c == nil {
		c = p.children.Get()
	}
	if extent || root == nil {
		root = c
	}
	if root == c {
		c.shown.Store(h)
	}
	c.top.Store(top)
	if root == c || top == nil {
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

// Lookup is Value, and reports whether that nearest context is idle.
func (p Pool[T]) Lookup(ctx context.Context) (value *T, ended bool) {
	c, ok := ctx.Value(childKey[T]{}).(*child[T])
	if !ok {
		return nil, false
	}
	value = c.value.Load()
	return value, value == nil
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
	if h, ok := ctx.(*child[T]).registrar().(*home[T]); ok {
		h.cancel(cause)
	}
}

// Free ends the extent of ctx, which was borrowed from p.
func (p Pool[T]) Free(ctx context.Context) {
	c := ctx.(*child[T])
	if !Reuse {
		c.Reset()
		return
	}
	h := c.homeNow()
	if h == nil {
		p.children.Release(c)
		return
	}
	c.Reset()
	if !c.left {
		// c never comes back to children. Without a replacement on this
		// processor, a later Get searches the parts of all the others.
		c.left = true
		p.children.Release(new(child[T]))
	}
	h.put(c)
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
	// child is idle. up is the root above a root, if the Done channel between them
	// is the same: what has another one learns of a cancellation from that.
	root, up atomic.Pointer[child[T]]

	// own is a cancel context under outer, or nil until user code needs one: it
	// calls Done, or the context package registers a derived context. Only a
	// root has one: a root with an extent, or one under a Done channel that the
	// context package does not know, so that the package keeps own to call
	// later and not the child, which can have another borrower by then.
	own atomic.Pointer[home[T]]

	// direct is set at the first need of a root that has no use for own.
	direct atomic.Bool

	// shown is, in a root, the home of the Done channel that it and the children
	// under it show, or nil until it is needed. It is set before root at a
	// borrow, and else under mu.
	shown atomic.Pointer[home[T]]

	// home is set at the first Done that shows user code a channel that can
	// close, and stays when the child is idle.
	home atomic.Pointer[home[T]]
	next *child[T] // in the home's idle
	left bool      // children has a replacement for it

	// mu guards outer against a holder that calls a method while the child is
	// borrowed or freed, and the choice between own and direct.
	mu sync.Mutex

	// outer is the parent of a root, and of a child whose parent is not one. It
	// is [ended] for the others and while the child is idle.
	outer  context.Context //nolint:containedctx // the parent, for one extent
	extent bool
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
	if r := c.root.Load(); r != nil {
		return r.show()
	}
	return ended
}

// show is registrar for a root, and sets shown.
func (r *child[T]) show() context.Context {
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
		if r.outer.Done() != nil {
			r.shown.Store(homeOf[T](r.outer))
		}
		r.direct.Store(true)
		return r.outer
	}
	own := &home[T]{}
	own.Context, own.cancel = context.WithCancelCause(r.outer)
	r.shown.Store(own)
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

// homeNow returns c's home, or nil if it has none. A caller that has kept c
// past its extent can call Done for the first time while c changes hands, and
// leave a home that is not the new borrower's: that one does not count.
func (c *child[T]) homeNow() *home[T] {
	h := c.home.Load()
	if h == nil {
		return nil
	}
	if r := c.root.Load(); r != nil && r.shown.Load() != h {
		return nil
	}
	return h
}

// Done implements [context.Context].
func (c *child[T]) Done() <-chan struct{} {
	if h := c.homeNow(); h != nil {
		return h.Done()
	}
	r := c.root.Load()
	if r == nil {
		return ended.Done()
	}
	done := r.show().Done()
	if h := r.shown.Load(); h != nil && h.Done() == done {
		c.home.Store(h)
	}
	return done
}

// Err implements [context.Context].
func (c *child[T]) Err() error {
	h := c.homeNow()
	if h != nil && h.closed() {
		return h.Err()
	}
	r := c.root.Load()
	if r == nil {
		if h != nil {
			return nil
		}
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
