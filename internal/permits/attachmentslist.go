// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package permits

import "sync/atomic"

// AttachmentsList is a wave's anchor in the discovery overlay: the
// [Attachments] nodes opened for one wave cycle, at most one per pool,
// reached by walkers through the stamp each account takes at install. The
// zero value is ready — no discovery need has arisen. Within a cycle the
// head moves one way: nil, through prepend-only installs, to the closed
// sentinel at the wave's Done sweep; Reset re-arms it for the next cycle.
// The anchor itself is lock-free — a wave-side lock would order against
// every pool's ledger mutex, so node contents are guarded by their own
// pool's mutex instead and the head by this discipline alone
// (WORKING_NOTES teardown settlement, item 6).
type AttachmentsList struct {
	head atomic.Pointer[Attachments]

	// settled holds the chain Close took until the enclosing wave impl
	// recycles (Reset): an anchor walker that loaded the head just before
	// the swap may still be traversing the entries, and every such walker
	// holds a strong wave reference across its walk, so the refs-drained
	// Reset bounds them all — the AccountList stash discipline, with the
	// wave's own refcount in the meta-lifetime role.
	settled *Attachments
}

// closedAttachments is the terminal head value: installed by Close, compared
// by address, never dereferenced.
var closedAttachments Attachments

// Find returns the node anchored here for pool, or nil. closed reports the
// anchor's terminal state: the wave cycle ended, and nothing can anchor
// here until the next cycle's Reset.
func (al *AttachmentsList) Find(pool *Pool) (at *Attachments, closed bool) {
	h := al.head.Load()
	if h == &closedAttachments {
		return nil, true
	}
	for e := h; e != nil; e = e.waveNext {
		if e.pool == pool {
			return e, false
		}
	}
	return nil, false
}

// Ensure returns pool's node, installing one if the cycle has none yet. A
// losing racer adopts the winner's node. closed reports that the Done sweep
// sealed the anchor first: the wave's bodies have all exited, a Done wave's
// anchors are definitionally empty, and the caller simply carries no stamp.
// The caller must pin the wave across the call — the install path's
// generation-guarded upgrade does.
func (al *AttachmentsList) Ensure(pool *Pool) (at *Attachments, closed bool) {
	if at, closed := al.Find(pool); at != nil || closed {
		return at, closed
	}
	fresh := attachmentsPool.Get()
	fresh.pool = pool
	for {
		h := al.head.Load()
		if h == &closedAttachments {
			attachmentsPool.Release(fresh)
			return nil, true
		}
		for e := h; e != nil; e = e.waveNext {
			if e.pool == pool {
				attachmentsPool.Release(fresh)
				return e, false
			}
		}
		fresh.waveNext = h
		if al.head.CompareAndSwap(h, fresh) {
			return fresh, false
		}
	}
}

// Close seals the anchor at the wave's Done sweep and stashes the taken
// chain for Reset to recycle: a straggling installer may still be walking
// the entries it loaded before the swap, pinned only by its strong wave
// reference, so the nodes must outlive every such reference — not just the
// sweep.
func (al *AttachmentsList) Close() {
	h := al.head.Swap(&closedAttachments)
	if h == &closedAttachments {
		panic("permits: attachments list closed twice")
	}
	al.settled = h
}

// Reset re-arms the anchor for the enclosing wave's next cycle and recycles
// the settled chain, each node asserted empty on its way back to the pool
// (Attachments.Reset). It runs at the impl's refs-drained recycle, where no
// anchor walker can remain. A head still holding live nodes means a cycle
// ended without its Done sweep.
func (al *AttachmentsList) Reset() {
	if h := al.head.Load(); h != nil && h != &closedAttachments {
		panic("permits: attachments list recycled while open")
	}
	al.head.Store(nil)
	for at := al.settled; at != nil; {
		next := at.waveNext
		attachmentsPool.Release(at)
		at = next
	}
	al.settled = nil
}
