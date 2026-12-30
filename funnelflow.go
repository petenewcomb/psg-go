// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"reflect"
	"unsafe"
)

// batchFlow is the flow of all values that an instance of a funnel has taken in: the
// tags of all of them, and the flow values that all of them share, by key and equal
// value (docs/plan/funnel.md, "Flows"). Flush sees it, and what is submitted from
// Accumulate and Flush carries it.
type batchFlow struct {
	started bool
	// head is the chain. The instance has one reference on it, and one on each
	// follow-up in it. The chain is that of the first item with the tags of the others
	// put in front, and without what they do not share.
	head *flowRiderNode
	// base is the part of the chain that the chain of every item ends with.
	base *flowRiderNode
	// values is the number of nodes in front of base that have a value.
	values int
}

// add takes in one item, whose chain is item. It returns the chain as it was, with the
// references on it, if that has follow-ups that have to go: the caller releases it.
func (b *batchFlow) add(item *flowRiderNode) (old *flowRiderNode) {
	if !b.started {
		b.started = true
		b.head, b.base = item, item
		nodeRef(item)
		flowRefRiders(item)
		return nil
	}
	if !item.has(b.base) {
		for b.base = b.base.next; !item.has(b.base); b.base = b.base.next {
		}
		b.count()
	}
	if b.head == b.base && item == b.base {
		return nil
	}

	for id := b.unshared(item); id != nil; id = b.unshared(item) {
		old = b.drop(id, old)
	}
	for n := item; n != b.base; n = n.next {
		switch {
		case n.id.kind == flowTagIdent:
			b.addTag(n)
		case n.inst != nil && n == item.binding(n.id) && b.head.binding(n.id) != nil && !b.hasFollowUp(n.inst):
			// The value stays in the flow, so each follow-up on it waits.
			n.inst.ref()
			b.head = newRiderNode(n.id, n.val, true, n.inst, b.head)
			b.values++
		}
	}
	return old
}

// unshared returns the key of a value that the chain shows and the item does not, or
// nil. The two can differ only in keys that one of them has in front of base.
func (b *batchFlow) unshared(item *flowRiderNode) *flowIdentity {
	for n := item; n != b.base; n = n.next {
		if n.hasVal && !b.shares(n.id, item) {
			return n.id
		}
	}
	n := b.head
	for left := b.values; left > 0; n = n.next {
		if !n.hasVal {
			continue
		}
		if !b.shares(n.id, item) {
			return n.id
		}
		left--
	}
	return nil
}

// shares reports whether the item shows the value that the chain shows under key id. It
// is true if the chain shows none.
func (b *batchFlow) shares(id *flowIdentity, item *flowRiderNode) bool {
	mine := b.head.binding(id)
	if mine == nil {
		return true
	}
	its := item.binding(id)
	return its != nil && sameFlowValue(mine.val, its.val)
}

// drop takes the values of key id out of the chain. old is what add is to return so
// far, and so is the result.
func (b *batchFlow) drop(id *flowIdentity, old *flowRiderNode) *flowRiderNode {
	var last *flowRiderNode
	followUps, inBase := false, false
	for n := b.head; n != nil; n = n.next {
		if n == b.base {
			inBase = true
		}
		if n.id == id {
			last = n
			followUps = followUps || n.inst != nil
			if inBase {
				b.base = n.next
			}
		}
	}
	chain := rebuild(b.head, last.next, func(n *flowRiderNode) bool { return n.id != id })
	switch {
	case followUps && old == nil:
		// All references on the follow-ups stay with the chain that goes, so the new
		// one takes its own.
		flowRefRiders(chain)
		old = b.head
	case followUps:
		// The first chain that went has a reference on each follow-up.
		for n := b.head; n != last.next; n = n.next {
			if n.id == id && n.inst != nil {
				_ = n.inst.unref(false, nil, nil) // not the last one
			}
		}
		nodeUnref(b.head)
	default:
		nodeUnref(b.head)
	}
	b.head = chain
	b.count()
	return old
}

func (b *batchFlow) count() {
	b.values = 0
	for n := b.head; n != b.base; n = n.next {
		if n.hasVal {
			b.values++
		}
	}
}

func (b *batchFlow) hasFollowUp(inst *flowInstance) bool {
	for n := b.head; n != b.base; n = n.next {
		if n.inst == inst {
			return true
		}
	}
	return false
}

// addTag takes in the tag of one node of an item, with one reference on its follow-up.
func (b *batchFlow) addTag(tag *flowRiderNode) {
	if tag.inst == nil {
		for n := b.head; n != b.base; n = n.next {
			if n.id == tag.id {
				return
			}
		}
		b.head = newRiderNode(tag.id, nil, false, nil, b.head)
		return
	}
	if b.hasFollowUp(tag.inst) {
		return
	}
	tag.inst.ref()
	rest := b.head
	b.head = newRiderNode(tag.id, nil, false, tag.inst, rest)
	if !tag.inst.definitional {
		return
	}
	// Another instance of the same tag comes from a flow that took the tag on by
	// itself. The two become one lifetime, so that the tag's own follow-up runs once.
	// Both are alive, as the chain has a reference on each. The first meeting merges
	// them, and mergeDefinitional ignores the others.
	for n := rest; n != nil; n = n.next {
		if n.inst != nil && n.inst.definitional && n.id == tag.id {
			tag.id.mergeMu.Lock()
			mergeDefinitional(tag.inst, n.inst)
			tag.id.mergeMu.Unlock()
			return
		}
	}
}

// take returns the chain with the references on it, and leaves the flow empty.
func (b *batchFlow) take() *flowRiderNode {
	head := b.head
	*b = batchFlow{}
	return head
}

// has reports whether part is n or follows it. Every chain has the empty one.
func (n *flowRiderNode) has(part *flowRiderNode) bool {
	for n != part && n != nil {
		n = n.next
	}
	return n == part
}

// binding returns the node that has the value of key id in a chain, or nil.
func (n *flowRiderNode) binding(id *flowIdentity) *flowRiderNode {
	for ; n != nil; n = n.next {
		if n.id == id && n.hasVal {
			return n
		}
	}
	return nil
}

func (n *flowRiderNode) hasFollowUps() bool {
	for ; n != nil; n = n.next {
		if n.inst != nil {
			return true
		}
	}
	return false
}

// sameFlowValue reports whether two flow values are equal. Values that cannot be
// compared are equal only if both come from the same attachment. Then they are one
// interface value, and copies of that have the same words.
func sameFlowValue(a, b any) bool {
	//nolint:gosec // both sides are interface values
	if *(*[2]unsafe.Pointer)(unsafe.Pointer(&a)) == *(*[2]unsafe.Pointer)(unsafe.Pointer(&b)) {
		return true
	}
	return reflect.TypeOf(a) == reflect.TypeOf(b) && reflect.ValueOf(a).Comparable() && a == b
}
