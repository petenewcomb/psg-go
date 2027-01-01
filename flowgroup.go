// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"errors"
	"slices"

	"github.com/petenewcomb/streampool/internal/omnipool"
)

// flowGroup makes a [flowInstance] a group: the follow-ups that an instance of a funnel
// took in with its items (docs/plan/funnel-follow-ups.md). A carrier has one reference on
// the group, whatever its size, and the group has one on each member. When the last carrier
// ends, the group releases its members instead of running a follow-up of its own.
//
// Members are added only while the funnel instance has the sole reference.
type flowGroup struct {
	members []groupMember
	// prev is the group that the funnel instance filled before this one, if any. This one
	// has a reference on it.
	prev *flowInstance
}

// groupMember is a follow-up in a group, or another group that came with an item.
type groupMember struct {
	id   *flowIdentity // the tag; groupIdentity for a group
	inst *flowInstance
}

// groupIdentity is the identity of all chain nodes that have a group or the tags of one.
var groupIdentity = &flowIdentity{kind: flowGroupIdent}

var flowGroupPool = omnipool.For[flowGroup]()

// Reset implements [omnipool.Resetter]. It keeps the memory of the members.
func (g *flowGroup) Reset() {
	clear(g.members)
	g.members = g.members[:0]
	g.prev = nil
}

// newGroup returns an empty group with one reference. It takes over the caller's reference
// on prev.
func newGroup(prev *flowInstance) *flowInstance {
	in := flowInstancePool.Get()
	in.group = flowGroupPool.Get()
	in.group.prev = prev
	in.count.Store(1)
	return in
}

// endGroup releases the members of a group without carriers, and then the group before it,
// and so on. If a follow-up panics or calls runtime.Goexit, the rest are still released.
//
//nolint:gocritic // see unrefAll
func (in *flowInstance) endGroup(atCall bool, wave *waveImpl, carrier *ctxMeta, err *error) {
	defer func() {
		if in != nil {
			in.endGroup(atCall, wave, carrier, err)
		}
	}()
	for in != nil {
		g, ended := in.group, in
		in = g.prev
		if in != nil && !in.drop() {
			in = nil
		}
		flowInstancePool.Release(ended)
		releaseMembers(g.members, atCall, wave, carrier, err)
		flowGroupPool.Release(g)
	}
}

//nolint:gocritic // see unrefAll
func releaseMembers(ms []groupMember, atCall bool, wave *waveImpl, carrier *ctxMeta, err *error) {
	defer func() {
		if len(ms) > 0 {
			releaseMembers(ms[1:], atCall, wave, carrier, err)
		}
	}()
	for ; len(ms) > 0; ms = ms[1:] {
		in := ms[0].inst
		switch {
		case !in.drop():
		case in.group != nil:
			in.endGroup(atCall, wave, carrier, err)
		default:
			if e := in.end(atCall, wave, carrier, true); e != nil {
				*err = errors.Join(*err, e)
			}
		}
	}
}

// without returns a new group with the members of in but those of tag id, or nil if there
// are none. The caller has a reference on in, and gets one on the new group.
func (in *flowInstance) without(id *flowIdentity) *flowInstance {
	var out *flowInstance
	seen := map[*flowInstance]struct{}{}
	var take func(*flowInstance)
	take = func(from *flowInstance) {
		for ; from != nil; from = from.group.prev {
			for _, m := range from.group.members {
				if _, dup := seen[m.inst]; dup || m.id == id {
					continue
				}
				seen[m.inst] = struct{}{}
				if m.inst.group != nil {
					take(m.inst)
					continue
				}
				if out == nil {
					out = newGroup(nil)
				}
				m.inst.ref()
				out.group.members = append(out.group.members, m)
			}
		}
	}
	take(in)
	return out
}

// suppressInGroups takes tag id out of the groups of a chain whose nodes only the caller
// has. Each group that changes is a new one, whose reference goes in created, in the order
// that buildFlowRiders needs: what is further from the head of the chain comes first.
func suppressInGroups(
	chain *flowRiderNode, id *flowIdentity, created []*flowInstance,
) []*flowInstance {
	for n := chain; n != nil; n = n.next {
		if n.id != groupIdentity || n.tags.tag(id) == nil {
			continue
		}
		tags := rebuild(n.tags, nil, func(t *flowRiderNode) bool { return t.id != id })
		nodeUnref(n.tags)
		n.tags = tags
		if n.inst == nil {
			continue
		}
		old := n.inst
		n.inst = old.without(id)
		if n.inst != nil {
			created = slices.Insert(created, slices.Index(created, old)+1, n.inst)
		}
	}
	return created
}

// tag returns the first node of id in a list of tags, or nil.
func (n *flowRiderNode) tag(id *flowIdentity) *flowRiderNode {
	for ; n != nil; n = n.next {
		if n.id == id {
			return n
		}
	}
	return nil
}

// smallMap is a map that is an array while it is small. The zero value is empty.
type smallMap[K comparable, V any] struct {
	n    int
	keys [8]K
	vals [8]V
	m    map[K]V // has all entries once there are more than fit in the arrays
}

func (s *smallMap[K, V]) get(k K) (v V, ok bool) {
	if s.n > len(s.keys) {
		v, ok = s.m[k]
		return v, ok
	}
	for i := range s.n {
		if s.keys[i] == k {
			return s.vals[i], true
		}
	}
	return v, false
}

func (s *smallMap[K, V]) put(k K, v V) {
	if s.n <= len(s.keys) {
		for i := range s.n {
			if s.keys[i] == k {
				s.vals[i] = v
				return
			}
		}
		if s.n < len(s.keys) {
			s.keys[s.n], s.vals[s.n] = k, v
			s.n++
			return
		}
		if s.m == nil {
			s.m = make(map[K]V)
		}
		for i, k := range s.keys {
			s.m[k] = s.vals[i]
		}
		s.n++
	}
	s.m[k] = v
}

// clear empties the map and keeps its memory.
func (s *smallMap[K, V]) clear() {
	m := s.m
	if s.n > len(s.keys) {
		clear(m)
	}
	*s = smallMap[K, V]{m: m}
}
