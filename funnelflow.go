// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import "sync/atomic"

// instanceFlow is the flow of an instance of a funnel (docs/plan/funnel.md, "Flows"):
// that of its pool, what [Funnel.Partition] added, and the tags of all values that the
// instance has taken in. Flush sees it, and what is submitted from Accumulate and Flush
// carries it.
type instanceFlow struct {
	// head is the chain. The instance has one reference on it, and one on each
	// follow-up in it.
	head *flowRiderNode
	// pool is the part of the chain that is the pool's flow.
	pool *flowRiderNode
	// own has what the partition added, as a chain of its own. An accumulate sees it in
	// front of the flow of its item. The instance has a reference on it, and the
	// references for head cover its follow-ups.
	own *flowRiderNode
}

// start gives a new instance its flow. opts are those of the partition. A follow-up
// among them starts here, and the instance's reference on it is that of its scope.
// ps is the pool, or nil if the instance is to have nothing of its flow ([EndFlows]).
// wv is the instance's wave.
func (f *instanceFlow) start(ps *poolScope, wv *waveImpl, opts []FlowOption) {
	if ps != nil {
		f.pool = ps.takeFlow()
	}
	f.head = f.pool
	if len(opts) == 0 {
		return
	}
	// With nothing in reads, they get just what the options add.
	m := newSealedCtxMeta()
	m.riders, m.split = f.pool, true
	m.wave = wv // the follow-ups belong to its pool
	m.buildFlowRiders(opts)
	nodeUnref(f.pool) // the new chain has its own
	f.head, f.own = m.riders, m.reads
	m.riders, m.reads = nil, nil
	unrefMeta(m)
}

// add takes in the tags of one item, whose chain is item.
func (f *instanceFlow) add(item *flowRiderNode) {
	for n := item; n != nil && n != f.pool; n = n.next {
		if n.id.kind == flowTagIdent {
			f.addTag(n)
		}
	}
}

// addTag takes in the tag of one node of an item, with one reference on its follow-up.
func (f *instanceFlow) addTag(tag *flowRiderNode) {
	var same *flowInstance // another instance of the same tag's own follow-up
	for n := f.head; n != nil; n = n.next {
		if n.id != tag.id {
			continue
		}
		if tag.inst == nil || n.inst == tag.inst {
			return
		}
		if same == nil && n.inst != nil && n.inst.definitional {
			same = n.inst
		}
	}
	if tag.inst != nil {
		tag.inst.ref()
	}
	f.head = newRiderNode(tag.id, nil, false, tag.inst, f.head)
	if same == nil || !tag.inst.definitional {
		return
	}
	// It comes from a flow that took the tag on by itself. The two become one lifetime,
	// so that the tag's own follow-up runs once. Both are alive, as the chain has a
	// reference on each. The first meeting merges them, and mergeDefinitional ignores
	// the others.
	tag.id.mergeMu.Lock()
	mergeDefinitional(tag.inst, same)
	tag.id.mergeMu.Unlock()
}

// reads returns the chain that an accumulate sees: the item's, with what the partition
// added in front. The caller gets a reference on it, and none on the follow-ups.
func (f *instanceFlow) reads(item *flowRiderNode) *flowRiderNode {
	nodeRef(item)
	return copyInFront(f.own, item)
}

func copyInFront(n, rest *flowRiderNode) *flowRiderNode {
	if n == nil {
		return rest
	}
	return n.copyOnto(n.inst, copyInFront(n.next, rest))
}

// itemMarks makes the marks of pools that are opened in an accumulate. It never gives the
// same one again, so a mark says nothing once its pool has ended.
var itemMarks atomic.Uint64

// markedValues puts the values of chain n, marked, in front of rest, whose reference it
// consumes. It takes no references on follow-ups.
func markedValues(n *flowRiderNode, mark uint64, rest *flowRiderNode) *flowRiderNode {
	if n == nil {
		return rest
	}
	rest = markedValues(n.next, mark, rest)
	if !n.hasVal {
		return rest
	}
	c := newRiderNode(n.id, n.val, true, n.inst, rest)
	c.itemOf = mark
	return c
}

// outward returns what a submit from pool from to the pool to around it carries of the
// chain riders: all but the values that arrived with the items of accumulates on the way.
// The caller gets a reference on it, and none on the follow-ups.
func outward(riders *flowRiderNode, from, to *poolScope) *flowRiderNode {
	nodeRef(riders)
	for ps := from; ps != to; ps = ps.meta.parent.wave.scope {
		if ps.itemMark == 0 {
			continue
		}
		var last *flowRiderNode
		for n := riders; n != nil; n = n.next {
			if n.itemOf == ps.itemMark {
				last = n
			}
		}
		if last != nil {
			rest := withoutMarked(riders, last)
			nodeUnref(riders)
			riders = rest
		}
	}
	return riders
}

// withoutMarked copies chain n down to last without the nodes that have the mark of last.
func withoutMarked(n, last *flowRiderNode) *flowRiderNode {
	switch {
	case n == last:
		nodeRef(last.next)
		return last.next
	case n.itemOf == last.itemOf:
		return withoutMarked(n.next, last)
	}
	return n.copyOnto(n.inst, withoutMarked(n.next, last))
}

// unmarked returns chain n without marks, with a reference on it: n itself if it has none.
func unmarked(n *flowRiderNode) *flowRiderNode {
	var last *flowRiderNode
	for m := n; m != nil; m = m.next {
		if m.itemOf != 0 {
			last = m
		}
	}
	if last == nil {
		nodeRef(n)
		return n
	}
	return copyUnmarked(n, last.next)
}

func copyUnmarked(n, stop *flowRiderNode) *flowRiderNode {
	if n == stop {
		nodeRef(stop)
		return stop
	}
	return newRiderNode(n.id, n.val, n.hasVal, n.inst, copyUnmarked(n.next, stop))
}

// take returns the chain with the references on it, and leaves the flow empty.
func (f *instanceFlow) take() *flowRiderNode {
	head := f.head
	nodeUnref(f.own)
	*f = instanceFlow{}
	return head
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
