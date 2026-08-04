// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package permits

import (
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAttachmentsList_ZeroValueIsUnopened(t *testing.T) {
	chk := require.New(t)
	var al AttachmentsList

	at, closed := al.Find(&Pool{})
	chk.Nil(at)
	chk.False(closed)
}

func TestAttachmentsList_EnsureAndFind(t *testing.T) {
	chk := require.New(t)
	var al AttachmentsList
	p1, p2, p3 := &Pool{}, &Pool{}, &Pool{}

	at1, closed := al.Ensure(p1)
	chk.False(closed)
	chk.NotNil(at1)
	chk.Same(p1, at1.pool)

	// Ensure is find-or-create: the second call returns the same node.
	again, closed := al.Ensure(p1)
	chk.False(closed)
	chk.Same(at1, again)

	at2, closed := al.Ensure(p2)
	chk.False(closed)
	chk.NotSame(at1, at2)

	found, closed := al.Find(p1)
	chk.False(closed)
	chk.Same(at1, found)
	found, closed = al.Find(p2)
	chk.False(closed)
	chk.Same(at2, found)
	found, closed = al.Find(p3)
	chk.False(closed)
	chk.Nil(found)

	al.Close()
	al.Reset()
}

func TestAttachmentsList_CloseSealsAnchor(t *testing.T) {
	chk := require.New(t)
	var al AttachmentsList
	p := &Pool{}

	_, closed := al.Ensure(p)
	chk.False(closed)
	al.Close()

	found, closed := al.Find(p)
	chk.Nil(found)
	chk.True(closed)
	at, closed := al.Ensure(p)
	chk.Nil(at)
	chk.True(closed)
	al.Reset()
}

func TestAttachmentsList_CloseTwicePanics(t *testing.T) {
	chk := require.New(t)
	var al AttachmentsList

	al.Close()
	chk.PanicsWithValue("permits: attachments list closed twice", al.Close)
}

func TestAttachmentsList_RecycleAssertsEmpty(t *testing.T) {
	chk := require.New(t)
	var al AttachmentsList

	at, _ := al.Ensure(&Pool{})
	e := episodePool.Get()
	at.episodes.PushBack(e)
	al.Close() // seals and stashes; the empty assert bites at recycle
	chk.PanicsWithValue("permits: attachments recycled while occupied", al.Reset)

	// Return the episode so the shared pool stays balanced; the node itself
	// was never recycled — exactly the panic's point.
	at.episodes.Remove(e)
	episodePool.Release(e)
}

func TestAttachmentsList_ResetRearms(t *testing.T) {
	chk := require.New(t)
	var al AttachmentsList
	p := &Pool{}

	// A never-used anchor re-arms trivially.
	al.Reset()

	first, closed := al.Ensure(p)
	chk.False(closed)
	chk.PanicsWithValue("permits: attachments list recycled while open", al.Reset)
	_ = first

	al.Close()
	al.Reset()

	// A fresh cycle anchors fresh nodes.
	next, closed := al.Ensure(p)
	chk.False(closed)
	chk.NotNil(next)
	al.Close()
	al.Reset()
}

// TestAttachmentsList_ConcurrentEnsureAndClose races installers for a few
// pools against the Done sweep and checks the discipline's invariants: within
// a cycle every Ensure for one pool agrees on a single node, and installers
// that lost to the sweep report closed rather than publishing.
func TestAttachmentsList_ConcurrentEnsureAndClose(t *testing.T) {
	chk := require.New(t)
	const rounds = 200
	const installers = 4
	pools := [3]*Pool{{}, {}, {}}

	for range rounds {
		var al AttachmentsList
		results := make([][len(pools)]*Attachments, installers)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := range installers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				for k, p := range pools {
					if at, closed := al.Ensure(p); !closed {
						results[i][k] = at
					}
				}
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			al.Close()
		}()
		close(start)
		wg.Wait()

		// Winners agree per pool, and the stash kept every published node
		// intact past the sweep — contents stay readable until Reset.
		for k, p := range pools {
			var w *Attachments
			for i := range installers {
				at := results[i][k]
				if at == nil {
					continue // lost to the sweep
				}
				if w == nil {
					w = at
				}
				chk.Same(w, at)
				chk.Same(p, at.pool)
			}
		}
		al.Reset()
	}
}
