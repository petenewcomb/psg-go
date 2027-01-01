// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

// Package pushlist provides a list that any number of goroutines add items to
// without a lock, and that gives its items out only all together, in the order
// of their pushes. Items embed [Link] to become linkable; the list itself
// allocates nothing. An item may belong to at most one list at a time.
//
// It has no way to look at the items in the list or to take one of them: so
// a push and a take each change only the list's head, in one atomic step. See package
// walklist for a list that is read in place, and package nbcq for a queue whose
// items leave one at a time.
package pushlist

import "sync/atomic"

// Item is the constraint for items stored in a [List]. Embedding [Link]
// satisfies it automatically.
type Item[T any] interface {
	// ListLink returns the item's embedded Link. Callers never call it
	// directly; it exists for the list's own use.
	ListLink() *Link[T]
}

// Link makes an item linkable into a [List]. Embed a Link field in the item
// type; its zero value is ready to use.
type Link[T any] struct {
	next atomic.Pointer[Link[T]]
	// item is the item that embeds this Link, set at the first push.
	item   T
	bound  bool // item is set
	linked bool
}

// ListLink implements [Item] on behalf of types that embed Link.
func (ln *Link[T]) ListLink() *Link[T] { return ln }

// List is an intrusive singly-linked list of items that embed [Link]. The
// zero value is an empty list ready to use.
type List[T Item[T]] struct {
	head atomic.Pointer[Link[T]]
}

// Push adds item to the list. It panics if item is already in any list. Any
// number of goroutines may push at once, also during a TakeAll.
func (l *List[T]) Push(item T) {
	ln := item.ListLink()
	if ln.linked {
		panic("pushlist: item is already in a list")
	}
	if !ln.bound {
		ln.item, ln.bound = item, true
	}
	ln.linked = true
	for {
		head := l.head.Load()
		ln.next.Store(head)
		if l.head.CompareAndSwap(head, ln) {
			return
		}
	}
}

// Empty reports whether the list is empty. The answer is stale as soon as
// another goroutine may push.
func (l *List[T]) Empty() bool { return l.head.Load() == nil }

// TakeAll empties the list and returns the items that were in it, in the order
// of their pushes. An item pushed meanwhile is in this chain or stays in the
// list for the next call.
func (l *List[T]) TakeAll() Chain[T] {
	if l.Empty() {
		return Chain[T]{} // an empty list costs no write
	}
	// The head is the last push, so this turns the chain round. The swap left it
	// to this call alone.
	var front *Link[T]
	for ln := l.head.Swap(nil); ln != nil; {
		next := ln.next.Load()
		ln.next.Store(front)
		front, ln = ln, next
	}
	return Chain[T]{front: front}
}

// Chain holds the items that [List.TakeAll] took. One goroutine at a time may
// use it.
type Chain[T Item[T]] struct {
	front *Link[T]
}

// Pop unlinks the item that was pushed first of those left, and returns it, or
// the zero value of T if none is left. The item may be pushed again.
func (c *Chain[T]) Pop() T {
	ln := c.front
	item := itemOf(ln)
	if ln != nil {
		c.front = ln.next.Load()
		ln.next.Store(nil)
		ln.linked = false
	}
	return item
}

// itemOf returns the item that embeds ln, or the zero value of T for nil.
func itemOf[T any](ln *Link[T]) T {
	if ln == nil {
		var zero T
		return zero
	}
	return ln.item
}
