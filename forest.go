// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"github.com/petenewcomb/streampool/internal/omnipool"
	"github.com/petenewcomb/streampool/internal/permits"
)

// This file is the root-package side of the lazy permit forest
// (docs/plan/forest-severability.md): the prefix-materialization walk over
// the meta chain. The anchor discipline lives in [permits.AccountList]; the
// walk only decides which metas need accounts and installs them in ancestry
// order.

// forestWalkPool recycles the walk's collected-meta lists.
var forestWalkPool = omnipool.ForSlice([]*ctxMeta(nil))

// ensureAccount returns cm's open account in p's forest, installing it — and
// one for every account-less live ancestor above it — at first structural
// need (docs/plan/forest-severability.md §Prefix materialization). The walk
// crosses permitRoots: the refcounted parent chain is the dispatch ancestry,
// and the claimant's own chain refs pin every ancestor for the duration of
// the call, so it needs no additional pinning. A nondeterministically
// parented meta (a flush or teardown fire, parented by whichever context
// pumped it) is walked like any other: accounts are discovery structure, and
// every money movement along them is topology-proof.
func (cm *ctxMeta) ensureAccount(p *permits.Pool) *permits.Account {
	// Classify upward: stop at the attachment point (the nearest open
	// account), collecting the live account-less metas passed on the way.
	// A closed entry or closed anchor is a settled admission — skipped, and
	// never the claimant's own, whose body is live and mid-claim.
	collected := forestWalkPool.Get()
	var attach *permits.Account
	// The parent loads are plain: no parent edge releases early until
	// meta-chain's exit-splice lands, at which point this walk swaps to
	// omnipool.AtomicRef's validating Load.
walk:
	for m := cm; m != nil; m = m.parent {
		a, anchorClosed := m.accounts.Find(p)
		switch {
		case a != nil && !a.Closed():
			attach = a
			break walk
		case anchorClosed || a != nil:
			if m == cm {
				panic("streampool: ensureAccount on a settled admission")
			}
		default:
			collected = append(collected, m)
		}
	}
	// Install top-down so each parent edge is set before its child
	// publishes. An anchor that closed since classify installs nothing, and
	// an adoption whose winner already settled contributes nothing: either
	// way the attachment point stands for the next level down.
	for i := len(collected) - 1; i >= 0; i-- {
		a, anchorClosed := collected[i].accounts.Install(p, attach)
		if anchorClosed || a.Closed() {
			if i == 0 {
				panic("streampool: claimant's account closed mid-claim")
			}
			continue
		}
		attach = a
	}
	forestWalkPool.Put(collected)
	return attach
}
