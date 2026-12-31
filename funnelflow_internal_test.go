// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"math/rand/v2"
	"testing"

	"github.com/stretchr/testify/require"
)

// The chain of an instance has the pool's flow and the tags and follow-ups of the tags
// of all its items, with one reference on each. The items' chains are random, with
// common parts.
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
		pool := grow(root, 2)
		ps := &poolScope{}
		ps.flow.Store(pool)
		var flow instanceFlow
		flow.start(ps, nil, nil)
		has := func(chain *flowRiderNode, is func(*flowRiderNode) bool) bool {
			for n := chain; n != nil; n = n.next {
				if is(n) {
					return true
				}
			}
			return false
		}
		chains := []*flowRiderNode{pool}
		for range 1 + r.IntN(4) {
			item := grow([]*flowRiderNode{nil, root, pool, pool}[r.IntN(4)], 2)
			chains = append(chains, item)
			flow.add(item)

			for _, k := range keys {
				require.Same(t, pool.binding(k), flow.head.binding(k), "seed %d", seed)
			}
			anyHas := func(is func(*flowRiderNode) bool) bool {
				for _, c := range chains {
					if has(c, is) {
						return true
					}
				}
				return false
			}
			for _, tag := range tags {
				is := func(n *flowRiderNode) bool { return n.id == tag }
				require.Equal(t, anyHas(is), has(flow.head, is), "seed %d", seed)
			}
			for _, inst := range insts {
				is := func(n *flowRiderNode) bool { return n.inst == inst }
				isTag := func(n *flowRiderNode) bool { return is(n) && n.id.kind == flowTagIdent }
				want := int64(1)
				if has(pool, is) || anyHas(isTag) {
					want = 2
				}
				require.Equal(t, want, inst.count.Load(), "seed %d", seed)
				require.Equal(t, want == 2, has(flow.head, is), "seed %d", seed)
			}
		}
	}
}
