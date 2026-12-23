// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

// Package canceltree gives each waiting party its own channel to wait on for a
// cancellation that many parties share.
//
// A select locks the channel of each of its cases, once when it parks and once
// when it wakes, so one Done channel in the selects of many goroutines is a
// lock that they all share. Here a cancellation goes down a tree instead. The
// root is a [Source], one for each Done channel. Below it are [Node] values, one
// for each party that waits and for each ancestor of such a party. A cancelled
// node closes its own channel and cancels the nodes below it.
package canceltree

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/petenewcomb/streampool/internal/dll"
)

// Node is one party in a tree. Its zero value is ready to use. It keeps its
// channel from one use to the next, until a cancellation closes it.
type Node struct {
	dll.Links[*Node]

	// below holds the nodes that joined under this one.
	below group

	// mu serializes the joins. in and ch are stable while joined is set.
	mu     sync.Mutex
	joined atomic.Bool
	in     *group
	ch     chan struct{}
}

// Joined returns the node's channel, or nil if the node is in no tree.
func (n *Node) Joined() <-chan struct{} {
	if !n.joined.Load() {
		return nil
	}
	return n.ch
}

// JoinNode puts n under parent, which must have joined and must not leave before
// n, and returns n's channel. It does nothing if n is in a tree already.
func (n *Node) JoinNode(parent *Node) <-chan struct{} {
	return n.join(&parent.below)
}

// JoinSource puts n under s and returns n's channel. It does nothing if n is in
// a tree already.
func (n *Node) JoinSource(s *Source) <-chan struct{} {
	return n.join(&s.below)
}

// JoinNothing makes n the root of a tree that only [Node.Cancel] cancels.
func (n *Node) JoinNothing() <-chan struct{} { return n.join(nil) }

// Cancel cancels n and the nodes under it, now or when they join.
func (n *Node) Cancel() {
	n.mu.Lock()
	if !n.joined.Load() {
		if n.ch == nil {
			n.ch = make(chan struct{})
		}
		n.joined.Store(true)
	}
	in := n.in
	n.mu.Unlock()
	if in != nil {
		in.mu.Lock()
		defer in.mu.Unlock()
		in.nodes.Remove(n)
	}
	select {
	case <-n.ch: // its own cancellation came first
	default:
		n.cancel()
	}
}

func (n *Node) join(g *group) <-chan struct{} {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.joined.Load() {
		if n.ch == nil {
			n.ch = make(chan struct{})
		}
		n.in = g
		if g != nil && !g.add(n) {
			n.cancel()
		}
		n.joined.Store(true)
	}
	return n.ch
}

// Leave takes n out of its tree, if it is in one. Nobody may use n meanwhile,
// and every node that joined under it must have left.
func (n *Node) Leave() {
	if !n.joined.Load() {
		return
	}
	if n.in != nil {
		n.in.remove(n)
	}
	n.below.reset()
	select {
	case <-n.ch:
		n.ch = nil
	default:
	}
	n.in = nil
	n.joined.Store(false)
}

func (n *Node) cancel() {
	close(n.ch)
	n.below.cancel()
}

// group is the set of nodes directly under one point of a tree. A cancellation
// holds the group's lock while it goes through the nodes, which keeps each one
// from leaving meanwhile. Locks are therefore nested from the root down.
type group struct {
	mu        sync.Mutex
	nodes     dll.List[*Node]
	cancelled bool
}

// add reports false, and does not add n, if the group was cancelled.
func (g *group) add(n *Node) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.cancelled {
		return false
	}
	g.nodes.PushBack(n)
	return true
}

func (g *group) remove(n *Node) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.nodes.Remove(n)
}

func (g *group) cancel() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.cancelled = true
	for n := g.nodes.Front(); n != nil; n = g.nodes.Front() {
		g.nodes.Remove(n)
		n.cancel()
	}
}

func (g *group) reset() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.nodes.Front() != nil {
		panic("canceltree: a node leaves before the nodes under it")
	}
	g.cancelled = false
}

// Source is the root of the tree of one Done channel. Contexts that share the
// channel share the source. It lasts until the channel closes.
type Source struct {
	below group
	done  <-chan struct{}

	enterOnce sync.Once
	entered   atomic.Bool
}

var sources sync.Map // <-chan struct{} -> *Source

// Of returns the source of ctx's Done channel, or nil if ctx cannot be
// cancelled or is cancelled already.
func Of(ctx context.Context) *Source {
	done := ctx.Done()
	if done == nil || closed(done) {
		return nil
	}
	v, ok := sources.Load(done)
	if !ok {
		v, _ = sources.LoadOrStore(done, &Source{done: done})
	}
	s := v.(*Source)
	if !s.entered.Load() {
		s.enter(ctx)
	}
	return s
}

// enter registers the source for the close of its channel.
func (s *Source) enter(ctx context.Context) {
	s.enterOnce.Do(func() {
		r := &registration{done: s.done, user: ctx}
		if a, ok := ctx.(afterFuncer); ok {
			context.AfterFunc(registrationWithAfterFunc{r, a}, s.cancel) //nolint:contextcheck // r stands for ctx
		} else {
			context.AfterFunc(r, s.cancel) //nolint:contextcheck // r stands for ctx
		}
		r.forgetUser()
		s.entered.Store(true)
	})
}

// cancel runs once, after done closed.
func (s *Source) cancel() {
	s.below.cancel()
	sources.Delete(s.done)
}

// registration is the context that a source gives to [context.AfterFunc]. It
// answers for the user's context while the package registers, and then forgets
// it, so that a source does not keep the values of the first context that came
// with its channel.
type registration struct {
	done <-chan struct{}
	mu   sync.Mutex
	user context.Context //nolint:containedctx // forgotten after the registration
}

// afterFuncer is the method that the context package calls if it does not know
// the Done channel.
type afterFuncer interface {
	AfterFunc(f func()) (stop func() bool)
}

type registrationWithAfterFunc struct {
	*registration
	afterFuncer
}

func (r *registration) forgetUser() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.user = nil
}

// Deadline implements [context.Context].
func (r *registration) Deadline() (time.Time, bool) { return time.Time{}, false }

// Done implements [context.Context].
func (r *registration) Done() <-chan struct{} { return r.done }

// Err implements [context.Context].
func (r *registration) Err() error {
	if closed(r.done) {
		return context.Canceled
	}
	return nil
}

// Value implements [context.Context].
func (r *registration) Value(key any) any {
	r.mu.Lock()
	user := r.user
	r.mu.Unlock()
	if user == nil {
		return nil
	}
	return user.Value(key)
}

func closed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}
