// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package canceltree_test

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/petenewcomb/streampool/internal/canceltree"
)

type key struct{}

func open(chk *require.Assertions, ch <-chan struct{}) {
	select {
	case <-ch:
		chk.Fail("the channel is closed")
	default:
	}
}

func TestSource_CancelReachesEveryNode(t *testing.T) {
	chk := require.New(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := canceltree.Of(ctx)

	var root, middle, leaf, other canceltree.Node
	rootCh := root.JoinSource(s)
	chans := []<-chan struct{}{rootCh, middle.JoinNode(&root), leaf.JoinNode(&middle), other.JoinNode(&root)}
	chk.Equal(rootCh, root.JoinSource(s), "a second join is no join")
	for _, ch := range chans {
		open(chk, ch)
	}
	cancel()
	for _, ch := range chans {
		<-ch
	}
	var late canceltree.Node
	<-late.JoinNode(&leaf)
}

func TestNode_LeaveAndUseAgain(t *testing.T) {
	chk := require.New(t)
	ctx, cancel := context.WithCancel(context.Background())
	var n canceltree.Node
	chk.Nil(n.Joined())
	first := n.JoinSource(canceltree.Of(ctx))
	n.Leave()
	chk.Nil(n.Joined())
	cancel()
	time.Sleep(5 * time.Millisecond)
	open(chk, first)

	ctx2, cancel2 := context.WithCancel(context.Background())
	second := n.JoinSource(canceltree.Of(ctx2))
	chk.Equal(first, second, "an open channel is kept")
	cancel2()
	<-second
	n.Leave()

	ctx3, cancel3 := context.WithCancel(context.Background())
	defer cancel3()
	open(chk, n.JoinSource(canceltree.Of(ctx3)))
	n.Leave()
}

func TestNode_LeaveBeforeTheNodesBelow(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var parent, child canceltree.Node
	parent.JoinSource(canceltree.Of(ctx))
	child.JoinNode(&parent)
	require.Panics(t, parent.Leave)
}

func TestOf(t *testing.T) {
	chk := require.New(t)
	chk.Nil(canceltree.Of(context.Background()))
	ctx, cancel := context.WithCancel(context.Background())
	s := canceltree.Of(ctx)
	chk.Same(s, canceltree.Of(context.WithValue(ctx, key{}, 1)), "one source for each channel")
	cancel()
	chk.Nil(canceltree.Of(ctx))
}

// A source keeps neither the first context that came with its channel nor a goroutine.
func TestOf_ForgetsTheFirstContext(t *testing.T) {
	chk := require.New(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	before := runtime.NumGoroutine()
	var freed atomic.Bool
	func() {
		p := &struct{ _ [64]byte }{}
		runtime.AddCleanup(p, func(int) { freed.Store(true) }, 0)
		canceltree.Of(context.WithValue(ctx, key{}, p))
	}()
	chk.LessOrEqual(runtime.NumGoroutine(), before)
	chk.Eventually(func() bool { runtime.GC(); return freed.Load() }, 5*time.Second, time.Millisecond)
}

// foreign has a Done channel that is not the context package's.
type foreign struct {
	context.Context //nolint:containedctx // a context of a foreign type
	done            chan struct{}
	err             error
}

func (f *foreign) Done() <-chan struct{} { return f.done }
func (f *foreign) Err() error {
	select {
	case <-f.done:
		return f.err
	default:
		return nil
	}
}

func TestOf_AForeignDoneChannel(t *testing.T) {
	chk := require.New(t)
	f := &foreign{context.Background(), make(chan struct{}), errors.New("the server stops")}
	s := canceltree.Of(f)
	chk.Same(s, canceltree.Of(f))
	var n canceltree.Node
	ch := n.JoinSource(s)
	open(chk, ch)
	close(f.done)
	<-ch
}

// afterFuncer is a foreign context with the AfterFunc method that the package documents.
type afterFuncer struct {
	foreign
	f func()
}

func (a *afterFuncer) AfterFunc(f func()) func() bool {
	a.f = f
	return func() bool { return false }
}

func TestOf_AForeignContextWithAfterFunc(t *testing.T) {
	a := &afterFuncer{foreign: foreign{context.Background(), make(chan struct{}), context.Canceled}}
	var n canceltree.Node
	ch := n.JoinSource(canceltree.Of(a))
	require.NotNil(t, a.f)
	close(a.done)
	a.f()
	<-ch
}

// Nodes join and leave while the cancellation goes through the tree. A node that
// is joined when it comes, or joins later, sees its channel close.
func TestTree_JoinAndLeaveDuringTheCancel(t *testing.T) {
	const parties = 8
	nodes := make([]canceltree.Node, parties)
	for range 2000 {
		ctx, cancel := context.WithCancel(context.Background())
		s := canceltree.Of(ctx)
		var parent canceltree.Node
		parent.JoinSource(s)
		var wg sync.WaitGroup
		for i := range nodes {
			wg.Go(func() {
				n := &nodes[i]
				for range i {
					n.JoinNode(&parent)
					n.Leave()
				}
				<-n.JoinNode(&parent)
				n.Leave()
			})
		}
		cancel()
		wg.Wait()
		parent.Leave()
	}
}

func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func TestNodeCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for name, join := range map[string]func(n *canceltree.Node){
		"not joined":     func(*canceltree.Node) {},
		"alone":          func(n *canceltree.Node) { n.JoinNothing() },
		"under a source": func(n *canceltree.Node) { n.JoinSource(canceltree.Of(ctx)) },
	} {
		t.Run(name, func(t *testing.T) {
			var root, before, after, next canceltree.Node
			join(&root)
			if root.Joined() != nil {
				before.JoinNode(&root)
			}
			root.Cancel()
			require.True(t, isClosed(root.Joined()))
			require.True(t, isClosed(after.JoinNode(&root)))
			if before.Joined() != nil {
				require.True(t, isClosed(before.Joined()))
			}
			before.Leave()
			after.Leave()
			root.Leave()
			require.False(t, isClosed(next.JoinSource(canceltree.Of(ctx))), "the source goes on")
			next.Leave()
			require.False(t, isClosed(root.JoinNothing()), "the node can be used again")
			root.Leave()
		})
	}
}

func TestNodeCancel_WithItsSource(t *testing.T) {
	for range 500 {
		ctx, cancel := context.WithCancel(context.Background())
		var root, child canceltree.Node
		root.JoinSource(canceltree.Of(ctx))
		var wg sync.WaitGroup
		wg.Go(root.Cancel)
		wg.Go(cancel)
		wg.Go(func() { <-child.JoinNode(&root) })
		wg.Wait()
		<-root.Joined()
		child.Leave()
		root.Leave()
	}
}
