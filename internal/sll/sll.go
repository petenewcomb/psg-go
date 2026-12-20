// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

// Package sll provides a generic intrusive singly-linked list that any
// number of goroutines may push to at once, without a lock. Items embed
// [Link] to become linkable; the list itself allocates nothing. An item may
// belong to at most one list at a time. Items leave a list only all
// together ([List.TakeAll]). For a list whose items leave one by one, and
// whose callers hold a lock, see package dll.
package sll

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
	next   *Link[T]
	item   T // the item that embeds this Link, while linked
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
// any list.
func (l *List[T]) Push(item T) {
	ln := item.ListLink()
	if ln.linked {
		panic("sll: item is already in a list")
	}
	ln.item, ln.linked = item, true
	for {
		ln.next = l.head.Load()
		if l.head.CompareAndSwap(ln.next, ln) {
			return
		}
	}
}

// Empty reports whether the list is empty.
func (l *List[T]) Empty() bool { return l.head.Load() == nil }

// Front returns the item pushed last, or the zero value of T if the list is
// empty. A walk from it with [List.Next] does not see the items pushed
// after it began.
func (l *List[T]) Front() T { return itemOf(l.head.Load()) }

// Next returns the item pushed before item, or the zero value of T if item
// was the first. item must be in the list.
func (l *List[T]) Next(item T) T { return itemOf(item.ListLink().next) }

// TakeAll empties the list and returns the items that were in it. No other
// goroutine may be walking the list.
func (l *List[T]) TakeAll() Chain[T] {
	if l.Empty() {
		return Chain[T]{} // an empty list costs no write
	}
	var front *Link[T]
	for ln := l.head.Swap(nil); ln != nil; {
		next := ln.next
		ln.next = front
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
		c.front = ln.next
		*ln = Link[T]{}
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
