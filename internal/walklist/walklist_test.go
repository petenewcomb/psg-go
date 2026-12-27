// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package walklist_test

import (
	"slices"
	"sync"
	"testing"

	"github.com/petenewcomb/streampool/internal/walklist"
	"github.com/stretchr/testify/require"
	"pgregory.net/rapid"
)

type node struct {
	walklist.Link[*node]
	id int
}

func walk(l *walklist.List[*node]) []int {
	ids := []int{}
	for n := l.Front(); n != nil; n = l.Next(n) {
		ids = append(ids, n.id)
	}
	return ids
}

func TestModel(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		chk := require.New(t)
		var l walklist.List[*node]
		model := []int{} // push order
		var free []*node
		ids := 0
		t.Repeat(map[string]func(*rapid.T){
			"push": func(*rapid.T) {
				n := &node{}
				if len(free) > 0 { // a removed item may be pushed again
					n, free = free[0], free[1:]
				}
				ids++
				n.id = ids
				l.Push(n)
				model = append(model, n.id)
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
	var l, other walklist.List[*node]
	n := &node{}
	l.Push(n)
	require.Panics(t, func() { l.Push(n) })
	require.Panics(t, func() { other.Push(n) })
	l.RemoveFront()
	require.NotPanics(t, func() { other.Push(n) })
}

// TestConcurrentPushes: no push is lost, and each walk meanwhile sees each
// pusher's items from its newest so far to its first, without a gap.
func TestConcurrentPushes(t *testing.T) {
	const pushers, each = 8, 2000
	var l walklist.List[*node]
	check := func() (total int) {
		last := make([]int, pushers) // the item seen last, plus one; 0 before the first
		for n := l.Front(); n != nil; n = l.Next(n) {
			p, i := n.id/each, n.id%each
			if last[p] != 0 {
				require.Equal(t, last[p]-2, i, "pusher %d", p)
			}
			last[p] = i + 1
			total++
		}
		for p, i := range last {
			require.LessOrEqual(t, i, 1, "pusher %d: the walk ended before its first item", p)
		}
		return total
	}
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
	for running := true; running; {
		select {
		case <-done:
			running = false
		default:
			check()
		}
	}
	require.Equal(t, pushers*each, check())
}

func TestAllocs(t *testing.T) {
	var l walklist.List[*node]
	nodes := []*node{{id: 1}, {id: 2}, {id: 3}}
	require.Zero(t, testing.AllocsPerRun(100, func() {
		for _, n := range nodes {
			l.Push(n)
		}
		for l.Front() != nil {
			l.RemoveFront()
		}
	}))
}
