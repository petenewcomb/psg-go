// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package sll_test

import (
	"slices"
	"sync"
	"testing"

	"github.com/petenewcomb/streampool/internal/sll"
	"github.com/stretchr/testify/require"
	"pgregory.net/rapid"
)

type node struct {
	sll.Link[*node]
	id int
}

func walk(l *sll.List[*node]) []int {
	ids := []int{}
	for n := l.Front(); n != nil; n = l.Next(n) {
		ids = append(ids, n.id)
	}
	return ids
}

func popAll(c sll.Chain[*node]) (ids []int, nodes []*node) {
	ids = []int{}
	for n := c.Pop(); n != nil; n = c.Pop() {
		ids, nodes = append(ids, n.id), append(nodes, n)
	}
	return ids, nodes
}

func TestModel(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		chk := require.New(t)
		var l sll.List[*node]
		model := []int{} // push order
		var free []*node
		ids := 0
		t.Repeat(map[string]func(*rapid.T){
			"push": func(*rapid.T) {
				n := &node{}
				if len(free) > 0 { // a popped item may be pushed again
					n, free = free[0], free[1:]
				}
				ids++
				n.id = ids
				l.Push(n)
				model = append(model, n.id)
			},
			"takeAll": func(*rapid.T) {
				got, nodes := popAll(l.TakeAll())
				chk.Equal(model, got, "the items come out in push order")
				free, model = append(free, nodes...), []int{}
			},
			"remove": func(t *rapid.T) {
				if len(model) == 0 {
					t.Skip("empty")
				}
				i := rapid.IntRange(0, len(model)-1).Draw(t, "from the front")
				n := l.Front()
				if i == 0 {
					l.RemoveFront()
				} else {
					prev := n
					for range i - 1 {
						prev = l.Next(prev)
					}
					n = l.Next(prev)
					l.RemoveNext(prev)
				}
				chk.Equal(model[len(model)-1-i], n.id)
				free = append(free, n)
				model = slices.Delete(model, len(model)-1-i, len(model)-i)
			},
			"": func(*rapid.T) {
				reversed := slices.Clone(model)
				slices.Reverse(reversed)
				chk.Equal(reversed, walk(&l), "a walk goes from the last push to the first")
				chk.Equal(len(model) == 0, l.Empty())
			},
		})
	})
}

func TestPushOfALinkedItemPanics(t *testing.T) {
	var l, other sll.List[*node]
	n := &node{}
	l.Push(n)
	require.Panics(t, func() { l.Push(n) })
	require.Panics(t, func() { other.Push(n) })
	taken := l.TakeAll()
	require.Panics(t, func() { l.Push(n) }, "a taken item is linked until its Pop")
	require.Same(t, n, taken.Pop())
	require.NotPanics(t, func() { other.Push(n) })
}

// TestConcurrentPushes: every item comes out once, each pusher's in its push
// order, while the list is walked and then while it is taken.
func TestConcurrentPushes(t *testing.T) {
	const pushers, each = 8, 2000
	run := func(meanwhile func(l *sll.List[*node]), l *sll.List[*node]) {
		var wg sync.WaitGroup
		for p := range pushers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := range each {
					l.Push(&node{id: p*each + i})
				}
			}()
		}
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		for {
			select {
			case <-done:
				return
			default:
				meanwhile(l)
			}
		}
	}
	check := func(ids []int) {
		require.Len(t, ids, pushers*each)
		next := make([]int, pushers)
		for _, id := range ids {
			require.Equal(t, next[id/each], id%each, "pusher %d", id/each)
			next[id/each]++
		}
	}

	var walked sll.List[*node]
	run(func(l *sll.List[*node]) { walk(l) }, &walked)
	ids, _ := popAll(walked.TakeAll())
	check(ids)

	var taken sll.List[*node]
	var all []int
	take := func(l *sll.List[*node]) {
		ids, _ := popAll(l.TakeAll())
		all = append(all, ids...)
	}
	run(take, &taken)
	take(&taken)
	check(all)
}

func TestAllocs(t *testing.T) {
	var l sll.List[*node]
	nodes := []*node{{id: 1}, {id: 2}, {id: 3}}
	require.Zero(t, testing.AllocsPerRun(100, func() {
		for _, n := range nodes {
			l.Push(n)
		}
		c := l.TakeAll()
		for n := c.Pop(); n != nil; n = c.Pop() {
			_ = n
		}
	}))
}
