// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package idlepool

// NewFixed returns a pool whose array of stacks has the given width, a power of
// two, from the start and never grows.
func NewFixed[T Item[T]](width int) *Pool[T] {
	p := &Pool[T]{fixed: true}
	if width > 1 {
		p.install(nil, width)
	}
	return p
}

// Width returns the number of stacks.
func (p *Pool[T]) Width() int {
	if arr := p.stacks.Load(); arr != nil {
		return len(arr.stacks)
	}
	return 1
}
