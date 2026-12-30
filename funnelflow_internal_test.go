// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"math/rand/v2"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSameFlowValue(t *testing.T) {
	type holder struct{ in any }
	slice := []int{1}
	attached := any(slice)
	again := attached
	require.True(t, sameFlowValue(1, 1))
	require.False(t, sameFlowValue(1, 2))
	require.False(t, sameFlowValue(1, int64(1)))
	require.True(t, sameFlowValue(nil, nil))
	require.False(t, sameFlowValue(nil, 1))
	require.True(t, sameFlowValue("a", string([]byte{'a'})))
	require.True(t, sameFlowValue(attached, again), "one attachment")
	require.False(t, sameFlowValue(attached, any(slice)), "two attachments")
	require.True(t, sameFlowValue(holder{1}, holder{1}))
	require.False(t, sameFlowValue(holder{slice}, holder{slice}))
	require.False(t, sameFlowValue(holder{1}, holder{slice}))
	require.False(t, sameFlowValue(holder{slice}, holder{1}))
	require.Zero(t, testing.AllocsPerRun(100, func() { sameFlowValue(attached, again) }))
}

// The chain of a batch shows the values that all its items show, and has the tags and
// follow-ups that it should, with one reference on each. The items' chains are random,
// with common parts.
func TestBatchFlow_Random(t *testing.T) {
	var keys, tags [4]*flowIdentity
	for i := range keys {
		keys[i], tags[i] = &flowIdentity{kind: flowKeyIdent}, &flowIdentity{kind: flowTagIdent}
	}
	for seed := range uint64(20_000) {
		r := rand.New(rand.NewPCG(seed, 0)) //nolint:gosec // a test
		var insts []*flowInstance
		slices := []any{[]int{1}, []int{1}}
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
					continue
				}
				val := any(r.IntN(2))
				if r.IntN(4) == 0 {
					val = slices[r.IntN(len(slices))]
				}
				chain = newRiderNode(keys[r.IntN(len(keys))], val, true, inst, chain)
			}
			return chain
		}
		root := grow(nil, 3)
		mid := grow(root, 2)
		var batch batchFlow
		var items []*flowRiderNode
		for range 1 + r.IntN(4) {
			item := grow([]*flowRiderNode{nil, root, mid, mid}[r.IntN(4)], 2)
			items = append(items, item)
			if old := batch.add(item); old != nil {
				for n := old; n != nil; n = n.next {
					if n.inst != nil {
						_ = n.inst.unref(false, nil, nil)
					}
				}
				nodeUnref(old)
			}

			values := 0
			inBase := false
			for n := batch.head; n != nil; n = n.next {
				if inBase = inBase || n == batch.base; !inBase && n.hasVal {
					values++
				}
			}
			require.Equal(t, values, batch.values, "seed %d", seed)
			for _, it := range items {
				require.True(t, it.has(batch.base), "seed %d", seed)
			}
			for _, k := range keys {
				want := items[0].binding(k)
				for _, it := range items {
					if b := it.binding(k); want != nil && (b == nil || !sameFlowValue(b.val, want.val)) {
						want = nil
					}
				}
				got := batch.head.binding(k)
				require.Equal(t, want == nil, got == nil, "seed %d", seed)
				if want != nil {
					require.True(t, sameFlowValue(want.val, got.val), "seed %d", seed)
				}
			}
			has := func(chain *flowRiderNode, is func(*flowRiderNode) bool) bool {
				for n := chain; n != nil; n = n.next {
					if is(n) {
						return true
					}
				}
				return false
			}
			anyHas := func(is func(*flowRiderNode) bool) bool {
				for _, it := range items {
					if has(it, is) {
						return true
					}
				}
				return false
			}
			for _, tag := range tags {
				is := func(n *flowRiderNode) bool { return n.id == tag }
				require.Equal(t, anyHas(is), has(batch.head, is), "seed %d", seed)
			}
			for _, inst := range insts {
				refs := int64(1)
				for n := batch.head; n != nil; n = n.next {
					if n.inst == inst {
						refs++
					}
				}
				require.Equal(t, refs, inst.count.Load(), "seed %d", seed)
				isTag := func(n *flowRiderNode) bool { return n.inst == inst && n.id.kind == flowTagIdent }
				if anyHas(isTag) {
					require.Equal(t, int64(2), refs, "seed %d", seed)
				}
				require.LessOrEqual(t, refs, int64(2), "seed %d", seed)
				for _, it := range items {
					// The follow-up of a value that an item shows waits as long as the batch shows it.
					for _, k := range keys {
						if b := it.binding(k); b != nil && b.inst == inst && batch.head.binding(k) != nil {
							require.Equal(t, int64(2), refs, "seed %d", seed)
						}
					}
				}
			}
		}
	}
}
