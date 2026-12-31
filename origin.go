// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import "context"

// OriginFlow returns a read-only context positioned at the originating flow
// of the body ctx belongs to — the context of whatever made this body run —
// so the existing reads compose: key.From(origin), tag.InFlow(origin), and
// OriginFlow(origin) walks further up the chain, one branch point of the
// causal river network per application (docs/decisions/flow-design.md, "The
// river network"; docs/decisions/context-pinning-and-origin-access.md).
//
// What the origin is, per body:
//
//   - a task or accumulate body's origin is its dispatching body — the flow
//     it branched off from;
//   - a skim handler's origin is the DRIVE flow (the drain or TrySkim caller) —
//     the layering confluence its item merged into, distinct from the item's
//     own chain, which the handler already runs under;
//   - a funnel flush's origin is the accumulate that set the plan in effect
//     (see [FlushPlan]), or the instance's first. It shows the flow of its own
//     item;
//   - a follow-up fire has NO origin (ok false): the fire IS its last
//     carrier's continuation — its own ctx already reads the origin's flows;
//   - top-level and framework-pumped contexts have none (ok false) — honest
//     absence.
//
// The relationship is passive and causal — the origin occasioned this body;
// nothing in it pumps this body's execution — which is why a scope-flavored
// or drive-flavored name would be wrong (see the record's naming trail).
//
// The returned context is READ-ONLY and valid within the current synchronous
// extent (the driver-contexts machinery guarantees exactly that lifetime; the
// flush origin specifically is valid within the flush body). To keep it, pin
// or hold it while still inside: PinFlow(origin) / HoldFlow(origin).
func OriginFlow(ctx context.Context) (origin context.Context, ok bool) {
	m, found := metaFromContext(ctx)
	if !found {
		return nil, false
	}
	m.vetNotExpiredPin()

	var o *ctxMeta
	switch {
	case m.fire:
		// A follow-up fire meta, async or inline (marked at its creation). The
		// fire is the last carrier's continuation; there is no origin behind
		// it.
		return nil, false
	default:
		// Every other body, scope and WithFlow call: the causal parent. For a flush it is the
		// accumulate that set the plan in effect. For a skim
		// handler's per-item child meta this is the drive; for a borrowed
		// task/accumulate body meta it is the dispatcher; for a pinned ctx it
		// is the pinned source. permitRoot does not stop this hop — origin is
		// exactly the cross-extent relationship the parent link was kept
		// refcounted for.
		o = m.parent
	}
	if o == nil || o.selfCtx == nil {
		return nil, false
	}
	return o.selfCtx, true
}
