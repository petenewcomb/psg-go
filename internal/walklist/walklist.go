// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

// Package walklist provides a singly-linked list that goroutines walk without a
// lock while others change it. A walk goes from the newest item to the oldest.
// Items embed [Link] to become linkable; the list itself allocates nothing. An
// item may belong to at most one list at a time.
//
// Pushes may run at the same time as each other. A removal may not run at the
// same time as another change: the callers serialize them.
//
// A walk that stands on an item when the item leaves the list goes where the
// item's link points, which is another list once the item was pushed there.
// A caller that reuses removed items must make its walks notice that.
//
// See package pushlist for a list that is not walked, whose items leave all
// together, and package dll for a list with removal from any place, whose
// callers serialize the walks too.
package walklist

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
	// item is the item that embeds this Link. It is set at the first push and
	// never changes after, so a walk may read it at any time.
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

// Push links item at the front of the list. It panics if item is already in
// any list. Walks and other pushes may run at the same time, but no removal.
func (l *List[T]) Push(item T) {
	ln := item.ListLink()
	if ln.linked {
		panic("walklist: item is already in a list")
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

// Empty reports whether the list is empty.
func (l *List[T]) Empty() bool { return l.head.Load() == nil }

// Front returns the item pushed last, or the zero value of T if the list is
// empty. A walk from it with [List.Next] goes from the newest item to the
// oldest, and does not see the items pushed after it began.
func (l *List[T]) Front() T { return itemOf(l.head.Load()) }

// Next returns the item pushed before item, or the zero value of T if item
// was the first. item must be in the list.
func (l *List[T]) Next(item T) T { return itemOf(item.ListLink().next.Load()) }

// RemoveFront takes the first item out of the list, which must not be empty.
// No other change of the list may run at the same time.
func (l *List[T]) RemoveFront() {
	ln := l.head.Load()
	l.head.Store(ln.next.Load())
	ln.linked = false
}

// RemoveNext takes the item after prev out of the list. prev must be in the
// list and not be the last. No other change of the list may run at the same time.
func (l *List[T]) RemoveNext(prev T) {
	p := prev.ListLink()
	ln := p.next.Load()
	p.next.Store(ln.next.Load())
	ln.linked = false
}

// itemOf returns the item that embeds ln, or the zero value of T for nil.
func itemOf[T any](ln *Link[T]) T {
	if ln == nil {
		var zero T
		return zero
	}
	return ln.item
}
