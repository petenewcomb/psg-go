// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import "sync/atomic"

// instanceFlow is the flow of an instance of a funnel (docs/plan/funnel.md, "Flows"):
// that of its scope, what [Funnel.Partition] added, and the tags of all values that the
// instance has taken in. Flush sees it, and what is submitted from Accumulate and Flush
// carries it.
//
// The follow-ups of the values are in a group (docs/plan/funnel-follow-ups.md). What is
// submitted holds the group as it is then, so the next value opens a new one if that work
// is not done.
type instanceFlow struct {
	// head is the chain. The instance has one reference on it, and one on each
	// follow-up in it. Once a value has brought a tag or a follow-up, its first node has
	// the group and the tags, and base comes after it.
	head *flowRiderNode
	// base is the part of the chain that is there from the start.
	base *flowRiderNode
	// scope is the part of base that is the scope's flow.
	scope *flowRiderNode
	// own has what the partition added, as a chain of its own. An accumulate sees it in
	// front of the flow of its item. The instance has a reference on it, and the
	// references for head cover its follow-ups.
	own *flowRiderNode

	// open is the group in head that takes in follow-ups, or nil. The reference on it is
	// the one that comes with head.
	open *flowInstance
	// tags are the tags that values brought and base does not have. The instance has a
	// reference on the list. A node of a tag with a follow-up of its own (NewFlowTag) has
	// an instance of that, which the group keeps alive.
	tags *flowRiderNode
	// known has each tag of a value, with such an instance if there is one.
	known smallMap[*flowIdentity, *flowInstance]
	// members are those of open and of the groups before it.
	members smallMap[*flowInstance, struct{}]
}

// start gives a new instance its flow. opts are those of the partition. A follow-up
// among them starts here, and the instance's reference on it is like that of a WithFlow call.
// rs is the scope, or nil if the instance is to have nothing of its flow ([EndFlows]).
// wv is the instance's wave.
func (f *instanceFlow) start(rs *runScope, wv *waveImpl, opts []FlowOption) {
	if rs != nil {
		f.scope = rs.takeFlow()
	}
	f.head, f.base = f.scope, f.scope
	if len(opts) == 0 {
		return
	}
	// With nothing in reads, they get just what the options add.
	m := newSealedCtxMeta()
	m.riders, m.split = f.scope, true
	m.wave = wv // the follow-ups belong to its scope
	m.buildFlowRiders(opts)
	nodeUnref(f.scope) // the new chain has its own
	f.head, f.base, f.own = m.riders, m.riders, m.reads
	m.riders, m.reads = nil, nil
	unrefMeta(m)
}

// add takes in the tags of one item, whose chain is item, and their follow-ups.
func (f *instanceFlow) add(item *flowRiderNode) {
	open, tags := f.open, f.tags
	for n := item; n != nil && n != f.scope; n = n.next {
		switch n.id.kind {
		case flowTagIdent:
			// The follow-up first: addTag relies on the reference.
			f.addFollowUp(n.id, n.inst)
			f.addTag(n.id, n.inst)
		case flowFollowUpIdent:
			f.addFollowUp(n.id, n.inst)
		case flowGroupIdent:
			f.addGroup(n)
		}
	}
	if f.open == open && f.tags == tags {
		return
	}
	if f.open != nil && f.open == open && open.count.Load() > 1 {
		f.open = newGroup(open) // so that a group has the same tags wherever it is
	}
	nodeRef(f.base)
	head := newRiderNode(groupIdentity, nil, false, f.open, f.base)
	nodeRef(f.tags)
	head.tags = f.tags
	nodeUnref(f.head)
	f.head = head
}

// addGroup takes in the group and the tags of a node, as one member.
func (f *instanceFlow) addGroup(n *flowRiderNode) {
	in, id := n.inst, groupIdentity
	// A group of one is taken apart, so that a value that goes round through funnels does
	// not end up in a group inside a group and so on.
	for in != nil && in.group != nil && in.group.prev == nil && len(in.group.members) == 1 {
		in, id = in.group.members[0].inst, in.group.members[0].id
	}
	if in != nil {
		if _, ok := f.members.get(in); ok && in == n.inst {
			return // its tags came with it
		}
		f.addFollowUp(id, in)
	}
	for t := n.tags; t != nil; t = t.next {
		if in == nil {
			f.addTag(t.id, nil)
		} else {
			f.addTag(t.id, t.inst)
		}
	}
}

// addFollowUp puts a follow-up or a group in the open group, with one reference, unless the
// instance has it.
func (f *instanceFlow) addFollowUp(id *flowIdentity, in *flowInstance) {
	if in == nil {
		return
	}
	if _, ok := f.members.get(in); ok {
		return
	}
	f.members.put(in, struct{}{})
	in.ref()
	if f.open == nil || f.open.count.Load() > 1 {
		// Work that was submitted earlier does not carry the new one.
		f.open = newGroup(f.open)
	}
	f.open.group.members = append(f.open.group.members, groupMember{id: id, inst: in})
}

// addTag takes in a tag. in is its follow-up, or nil.
func (f *instanceFlow) addTag(id *flowIdentity, in *flowInstance) {
	if in != nil && !in.definitional {
		in = nil
	}
	same, known := f.known.get(id)
	if !known {
		if known = f.base.hasTag(id); known {
			same = f.base.ownFollowUp(id)
			f.known.put(id, same)
		}
	}
	if !known || same == nil && in != nil {
		f.tags = newRiderNode(id, nil, false, in, f.tags)
		f.known.put(id, in)
		return
	}
	if in == nil || in == same {
		return
	}
	// It comes from a flow that took the tag on by itself. The two become one lifetime,
	// so that the tag's own follow-up runs once. Both are alive, as the instance has a
	// reference on each. The first meeting merges them, and mergeDefinitional ignores
	// the others.
	id.mergeMu.Lock()
	mergeDefinitional(in, same)
	id.mergeMu.Unlock()
}

// hasTag reports whether tag id is in a chain. It does not look at follow-ups, as a chain
// can be read after theirs have ended.
func (n *flowRiderNode) hasTag(id *flowIdentity) bool {
	for ; n != nil; n = n.next {
		if n.id == id || n.id == groupIdentity && n.tags.tag(id) != nil {
			return true
		}
	}
	return false
}

// ownFollowUp returns the first instance of tag id's own follow-up (NewFlowTag) in a
// chain, or nil. The caller, or what it runs in, has a reference on all follow-ups in it.
func (n *flowRiderNode) ownFollowUp(id *flowIdentity) *flowInstance {
	for ; n != nil; n = n.next {
		t := n
		if n.id == groupIdentity {
			t = n.tags.tag(id)
		}
		if n.inst != nil && t != nil && t.id == id && t.inst != nil && t.inst.definitional {
			return t.inst
		}
	}
	return nil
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

// itemMarks makes the marks of scopes that are opened in an accumulate. It never gives the
// same one again, so a mark says nothing once its scope has ended.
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

// outward returns what a submit from scope from to the scope to around it carries of the
// chain riders: all but the values that arrived with the items of accumulates on the way.
// The caller gets a reference on it, and none on the follow-ups.
func outward(riders *flowRiderNode, from, to *runScope) *flowRiderNode {
	nodeRef(riders)
	for rs := from; rs != to; rs = rs.meta.parent.wave.scope {
		if rs.itemMark == 0 {
			continue
		}
		var last *flowRiderNode
		for n := riders; n != nil; n = n.next {
			if n.itemOf == rs.itemMark {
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
	c := n.copyOnto(n.inst, copyUnmarked(n.next, stop))
	c.itemOf = 0
	return c
}

// take returns the chain with the references on it, and leaves the flow empty.
func (f *instanceFlow) take() *flowRiderNode {
	head := f.head
	nodeUnref(f.own)
	nodeUnref(f.tags)
	f.head, f.base, f.scope, f.own, f.open, f.tags = nil, nil, nil, nil, nil, nil
	f.known.clear()
	f.members.clear()
	return head
}

// empty reports whether the flow is as take leaves it.
func (f *instanceFlow) empty() bool {
	return f.head == nil && f.own == nil && f.open == nil && f.tags == nil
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
