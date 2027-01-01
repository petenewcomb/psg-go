// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"github.com/petenewcomb/streampool/internal/permits"
)

// This file is the root-package side of the permit accounts: an admission
// opens its own per-pool account at first structural need — when it must
// stand in a pool's queues — and the anchor discipline lives in
// [permits.AccountList]. An account is the reservation home while its
// admission waits; a happy admission never opens one
// (docs/plan/pot-at-park.md).

// ensureAccount returns cm's open account in p, installing it at first
// need. A settled admission cannot open accounts again — its exit already
// ran the anchor's one sealing swap — and the claimant's own account cannot
// close mid-claim, because its body is live and settlement follows exit.
func (cm *ctxMeta) ensureAccount(p *permits.Pool) *permits.Account {
	a, anchorClosed := cm.accounts.Find(p)
	switch {
	case a != nil && !a.Closed():
		return a
	case anchorClosed || a != nil:
		panic("streampool: ensureAccount on a settled admission")
	}
	a, anchorClosed = cm.accounts.Install(p)
	if anchorClosed || a.Closed() {
		panic("streampool: claimant's account closed mid-claim")
	}
	return a
}
