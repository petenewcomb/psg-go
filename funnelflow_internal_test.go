// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"maps"
	"math/rand/v2"
	"testing"

	"github.com/stretchr/testify/require"
)

// The flow of an instance has the scope's flow, and the tags of all its items with their
// follow-ups, with one reference on each. The items' chains are random, with common parts,
// and some come from another funnel. Work that carries the flow at some point has what the
// items brought until then, and no more.
func TestInstanceFlow_Random(t *testing.T) {
	var keys, tags [4]*flowIdentity
	for i := range keys {
		keys[i], tags[i] = &flowIdentity{kind: flowKeyIdent}, &flowIdentity{kind: flowTagIdent}
	}
	for seed := range uint64(20_000) {
		r := rand.New(rand.NewPCG(seed, 0)) //nolint:gosec // a test
		var insts []*flowInstance
		// grow puts up to n random nodes in front of a chain.
		grow := func(chain *flowRiderNode, n int) *flowRiderNode {
			nodeRef(chain)
			for range r.IntN(n + 1) {
				var inst *flowInstance
				if r.IntN(3) == 0 {
					inst = &flowInstance{}
					inst.count.Store(1)
					insts = append(insts, inst)
				}
				if r.IntN(3) == 0 {
					chain = newRiderNode(tags[r.IntN(len(tags))], nil, false, inst, chain)
				} else {
					chain = newRiderNode(keys[r.IntN(len(keys))], r.IntN(2), true, inst, chain)
				}
			}
			return chain
		}
		root := grow(nil, 3)
		scope := grow(root, 2)
		rs := &runScope{}
		rs.flow.Store(scope)
		var flow instanceFlow
		flow.start(rs, nil, nil)
		type carrier struct {
			head *flowRiderNode
			has  map[*flowInstance]bool
		}
		var carriers []carrier
		wantTags, wantInsts := map[*flowIdentity]bool{}, map[*flowInstance]bool{}
		note := func(chain *flowRiderNode, all bool) {
			for n := chain; n != nil; n = n.next {
				isTag := n.id.kind == flowTagIdent
				if isTag {
					wantTags[n.id] = true
				}
				if n.inst != nil && (all || isTag) {
					wantInsts[n.inst] = true
				}
			}
		}
		note(scope, true)
		for range 1 + r.IntN(6) {
			item := grow([]*flowRiderNode{nil, root, scope, scope}[r.IntN(4)], 2)
			note(item, false)
			if r.IntN(3) == 0 {
				var other instanceFlow // a funnel before this one
				other.start(nil, nil, nil)
				other.add(item)
				item = other.take()
			}
			flow.add(item)

			for _, k := range keys {
				require.Same(t, scope.binding(k), flow.head.binding(k), "seed %d", seed)
			}
			for _, tag := range tags {
				require.Equal(t, wantTags[tag], flow.head.hasTag(tag), "seed %d", seed)
			}
			got := map[*flowInstance]bool{}
			members(flow.head, got)
			require.Equal(t, wantInsts, got, "seed %d", seed)
			for i, c := range carriers {
				got := map[*flowInstance]bool{}
				members(c.head, got)
				require.Equal(t, c.has, got, "seed %d, carrier %d", seed, i)
			}
			if r.IntN(2) == 0 {
				flowRefRiders(flow.head)
				nodeRef(flow.head)
				carriers = append(carriers, carrier{flow.head, maps.Clone(wantInsts)})
			}
		}

		// What the test has not released keeps the follow-ups from their end.
		for _, c := range append(carriers, carrier{head: flow.take()}) {
			flowUnrefRiders(c.head, nil, nil)
			nodeUnref(c.head)
		}
		require.True(t, flow.empty())
		for _, inst := range insts {
			// Groups of the funnels before still have theirs.
			require.Positive(t, inst.count.Load(), "seed %d", seed)
		}
	}
}

// members puts the follow-ups of a chain in got, those in groups included.
func members(chain *flowRiderNode, got map[*flowInstance]bool) {
	var add func(in *flowInstance)
	add = func(in *flowInstance) {
		if in.group == nil {
			got[in] = true
			return
		}
		for ; in != nil; in = in.group.prev {
			for _, m := range in.group.members {
				add(m.inst)
			}
		}
	}
	for n := chain; n != nil; n = n.next {
		if n.inst != nil {
			add(n.inst)
		}
	}
}

func TestSmallMap(t *testing.T) {
	var s smallMap[int, int]
	for round := range 4 {
		n := []int{3, 8, 9, 100}[round]
		for i := range n {
			_, ok := s.get(i)
			require.False(t, ok)
			s.put(i, i)
			s.put(i, -i)
		}
		for i := range n {
			v, ok := s.get(i)
			require.True(t, ok)
			require.Equal(t, -i, v)
		}
		s.clear()
	}
}
