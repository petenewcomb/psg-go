// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"slices"
	"sync"

	"github.com/petenewcomb/streampool/internal/omnipool"
)

// ─────────────────────────────────────────────────────────────────────────────
// Flows — riders on the causal DAG (docs/decisions/flow-design.md).
//
// A flow is the causal DAG of work the framework already maintains: nodes are
// work items, edges are submits (plus the funnel accumulate→flush fan-in).
// Flows always exist and are never constructed; the API below only shapes
// *riders* — values and completion hooks that propagate along the DAG's edges.
//
// Riders come in two kinds, split by whether a merge operator exists at
// fan-in. Values ([FlowKey]) are path-scoped: inherited verbatim along dispatch
// chains, but not past a fan-in: a flush has those of its scope and its partition. Follow-up
// lifetimes ([FlowTag]) are DAG-scoped: reference counts merge trivially, so
// they union through everything, including funnels.
//
// Mechanically, the rider set is a linked chain of one-binding nodes headed by
// one pointer on the pooled ctxMeta, walked head→next on read
// (docs/decisions/flow-rider-chain.md). Dispatches copy the head pointer
// (borrowBodyContext, ensureCtxMeta); a registering [WithFlow] call allocates
// only the nodes for its own additions and links them ahead of the inherited
// head; an instance of a funnel has a chain of its own (instanceFlow). The hot path pays one pointer
// copy. Nodes are immutable once published, so any number of goroutines walk a
// node concurrently without synchronization.
// ─────────────────────────────────────────────────────────────────────────────

type flowIdentKind int8

const (
	flowKeyIdent      flowIdentKind = iota + 1 // path-scoped, carries a value
	flowTagIdent                               // DAG-scoped, valueless
	flowFollowUpIdent                          // that of one FlowFollowUp, which nobody can ask for
	flowGroupIdent                             // see groupIdentity
)

// flowIdentity is the shared identity cell behind [FlowKey] and [FlowTag]:
// the *flowIdentity pointer is the identity. It deliberately has nonzero size
// — zero-size allocations share an address in Go, which would make every
// minted key identical.
type flowIdentity struct {
	kind flowIdentKind
	// definitionalFn is a tag's DEFINITIONAL follow-up, bound at declaration
	// (NewFlowTag(FlowFollowUp(h))): it fires ONCE per flow carrying the tag,
	// regardless of how many points infuse it. nil for a plain tag or a key. The
	// per-flow instance is minted at the first infusion and found-by-id in a shared
	// chain thereafter; across independent flows converging at a funnel it
	// coalesces (CP-R6b). Distinct from per-call [FlowTag.FollowUp].
	definitionalFn func(ctx context.Context, value any) error
	// mergeMu serializes this tag's coalescing union-find (CP-R6b): every merge of
	// two independent definitional instances and every count→0 deref of one takes
	// it, so the shared-node tree is mutated single-threaded. Per-tag granularity —
	// unrelated tags never contend, and a plain tag/key never locks it. It covers
	// the residual the funnel mu cannot: two different funnels racing to union the
	// same still-unmerged roots, and sibling derefs happening outside any funnel.
	mergeMu sync.Mutex
}

// FlowKey identifies a path-scoped flow rider carrying a value of type V.
// Mint one with [NewFlowKey]; the zero FlowKey identifies nothing (reads
// return absent, registration panics).
//
// Path-scoped means the key's bundle — its value and any follow-ups — is
// inherited verbatim along dispatch chains. It does not pass a funnel, where items with
// different values meet: a flush, and what it submits, has the values around [Run]
// and those given to [Funnel.Partition].
//
// By convention, name the variable for the value it carries — requestCtx,
// tenant, txn — so use sites read as sentences about the value:
// txn.Value(t), txn.From(ctx). See docs/decisions/flow-design.md.
type FlowKey[V any] struct {
	id *flowIdentity
}

// NewFlowKey mints a path-scoped flow key whose bundle carries a value of
// type V. Minting is a cold-path allocation: declare keys at package level or
// once per unit of structure — one key shared across many flows or one per
// flow, at the user's discretion.
func NewFlowKey[V any]() FlowKey[V] {
	return FlowKey[V]{id: &flowIdentity{kind: flowKeyIdent}}
}

// FlowTag identifies a DAG-scoped flow rider. Mint one with [NewFlowTag]; the
// zero FlowTag identifies nothing.
//
// A tag is structurally valueless — it has no type parameter and no value
// slot, which is what makes a data-bearing DAG-scoped rider unrepresentable:
// data has no canonical merge at fan-in, while a tag's presence and its
// follow-up reference counts merge trivially and so cross funnels.
//
// By convention, name the variable for the flow it identifies — checkout,
// ingestion, audit — so use sites read naturally: checkout.InFlow(ctx),
// checkout.FollowUp(fn).
type FlowTag struct {
	id *flowIdentity
}

// NewFlowTag mints a DAG-scoped flow tag. See [FlowTag] and [NewFlowKey] on
// minting granularity.
//
// An optional [FlowFollowUp]/[FlowFollowUpFn] binds a DEFINITIONAL follow-up to
// the tag's identity: it fires ONCE per flow carrying the tag, no matter how many
// points infuse it (idempotent), and coalesces across independent flows that
// converge at a funnel. This differs from a per-call [FlowTag.FollowUp] (a
// distinct lifetime per registration) and complements it. FlowFollowUp is just an
// option carrying the handler; here the tag binds it to its own identity.
func NewFlowTag(definitional ...FlowOption) FlowTag {
	id := &flowIdentity{kind: flowTagIdent}
	for i := range definitional {
		o := definitional[i]
		if o.kind != flowOptFollowUp || o.hasVal {
			panic("streampool: NewFlowTag accepts only a FlowFollowUp/FlowFollowUpFn option")
		}
		if id.definitionalFn != nil {
			panic("streampool: NewFlowTag accepts at most one definitional follow-up")
		}
		id.definitionalFn = o.fn
	}
	return FlowTag{id: id}
}

type flowOptionKind int8

const (
	flowOptValue flowOptionKind = iota + 1
	flowOptFollowUp
	flowOptInfuse
	flowOptSuppress
	flowOptDisconnect
	flowOptContinue
)

// FlowOption configures a [WithFlow] call. Obtain options from the methods on
// [FlowKey] and [FlowTag] (Value, FollowUp, Suppress) or from [Disconnect]; the zero
// FlowOption is invalid and panics when passed to WithFlow. It is a value type
// (no interface boxing), so a registering call allocates nothing warm.
type FlowOption struct {
	kind flowOptionKind
	id   *flowIdentity
	val  any
	// hasVal marks that val is a real binding: true for a Value and for a key
	// follow-up (which carries its value), false for a tag follow-up, suppress or
	// new-flow. It distinguishes a bound nil from "no value".
	hasVal bool
	// fn is the type-erased follow-up body: the registering FlowKey/FlowTag method
	// wraps the user's typed handler into this shape (value delivered as `any`, the
	// key's bundle value or nil for a tag). nil unless kind == flowOptFollowUp.
	fn func(ctx context.Context, value any) error
}

// Value returns a [FlowOption] that attaches v under k for the extent of a
// [WithFlow] call: every dispatch inside the call inherits it, transitively
// along the causal chain, until a nested call shadows it. It does not pass a funnel
// (see [FlowKey]). Read it back inside a body with [FlowKey.From]. To also run a hook at the
// flow's end with v in hand, use [FlowKey.FollowUp]/[FlowKey.FollowUpFn] instead.
func (k FlowKey[V]) Value(v V) FlowOption {
	if k.id == nil {
		panic("streampool: Value called on a zero FlowKey; mint with NewFlowKey")
	}
	return FlowOption{kind: flowOptValue, id: k.id, val: v, hasVal: true}
}

// From returns the value attached under k on ctx's flow, if any. The comma-ok
// form never panics: it reports (zero, false) on a ctx the framework has
// never stamped, outside any registering [WithFlow] call, below a fan-in whose items do
// not share it, or for the zero FlowKey.
func (k FlowKey[V]) From(ctx context.Context) (V, bool) {
	var zero V
	if k.id == nil {
		return zero, false
	}
	m, ok := metaFromContext(ctx)
	if !ok {
		return zero, false
	}
	// Nearest value node wins; a follow-up-only node (hasVal false) under the same
	// id is transparent — walk past it to the value it inherits.
	if n := m.flow().binding(k.id); n != nil {
		v, vok := n.val.(V)
		return v, vok
	}
	return zero, false
}

// InFlow reports whether the work associated with ctx is part of a flow
// carrying t. Presence is DAG-scoped: it ORs through fan-ins, so it remains
// true in work downstream of a funnel flush that folded tagged items. Never
// panics; false on a never-stamped ctx or for the zero FlowTag.
func (t FlowTag) InFlow(ctx context.Context) bool {
	if t.id == nil {
		return false
	}
	m, ok := metaFromContext(ctx)
	if !ok {
		return false
	}
	return m.flow().hasTag(t.id)
}

// FlowKeyFollowUp is the body registered by [FlowKey.FollowUp]; its Do runs once
// at the flow's end and receives the key's bundle value directly (the key's own
// rider is peeled before the call, so [FlowKey.From] would read absent inside —
// the argument is the value's channel). Its error propagates like a body's:
// joined into [WithFlow]'s return for an end reached before the call ends, or
// through the finishing wave's drain otherwise.
type FlowKeyFollowUp[T any] interface {
	Do(ctx context.Context, value T) error
}

// FlowKeyFollowUpFunc adapts a plain function to [FlowKeyFollowUp];
// [FlowKey.FollowUpFn] wraps one for you.
type FlowKeyFollowUpFunc[T any] func(ctx context.Context, value T) error

// Do calls f.
func (f FlowKeyFollowUpFunc[T]) Do(ctx context.Context, value T) error { return f(ctx, value) }

// FlowTagFollowUp is the body registered by [FlowTag.FollowUp]; its Do runs once
// at the flow's end. A tag carries no value, so it takes only a ctx. Error
// propagation as in [FlowKeyFollowUp].
type FlowTagFollowUp interface {
	Do(ctx context.Context) error
}

// FlowTagFollowUpFunc adapts a plain function to [FlowTagFollowUp];
// [FlowTag.FollowUpFn] wraps one for you.
type FlowTagFollowUpFunc func(ctx context.Context) error

// Do calls f.
func (f FlowTagFollowUpFunc) Do(ctx context.Context) error { return f(ctx) }

// FollowUp returns a [FlowOption] that binds v under k AND registers h to run
// once at the flow's end — when the registering [WithFlow] call has ended and all work
// carrying k's bundle has completed. h receives v directly (the value is an
// explicit argument, captured here at registration, so it is unambiguous — no
// ambient lookup, no order dependence). The follow-up runs under the enclosing
// rider set with k's own rider peeled, so [FlowKey.From] reads absent inside h
// and h's own dispatches do not re-fire it (re-extending the flow under k is an
// explicit re-stamp inside h). A valueless follow-up is a tag's; see
// [FlowTag.FollowUp]. For where h runs and what it may submit to, see [FlowFollowUp].
// See docs/decisions/flow-design.md.
//
// The bundle does not pass a funnel, so h runs when nothing can read v through the flow
// any more, which may be before the flush of what was made of the item. To run something
// when all that came from the item is done, use a tag's follow-up or [FlowFollowUpFn],
// with v captured:
//
//	streampool.WithFlow(ctx, submit, request.Value(r),
//		streampool.FlowFollowUpFn(func(context.Context) error { return r.Release() }))
//
// An accumulator that keeps a reference to what v refers to needs that too.
func (k FlowKey[V]) FollowUp(v V, h FlowKeyFollowUp[V]) FlowOption {
	if k.id == nil {
		panic("streampool: FollowUp called on a zero FlowKey; mint with NewFlowKey")
	}
	if h == nil {
		panic("streampool: FollowUp called with a nil handler")
	}
	return FlowOption{kind: flowOptFollowUp, id: k.id, val: v, hasVal: true,
		fn: func(ctx context.Context, value any) error {
			vv, _ := value.(V)
			return h.Do(ctx, vv)
		}}
}

// FollowUpFn is [FlowKey.FollowUp] sugar over a plain function.
func (k FlowKey[V]) FollowUpFn(v V, fn func(ctx context.Context, value V) error) FlowOption {
	if fn == nil {
		panic("streampool: FollowUpFn called with a nil function")
	}
	return k.FollowUp(v, FlowKeyFollowUpFunc[V](fn))
}

// FollowUp returns a [FlowOption] that registers h to run once at the
// registration's end — when the registering [WithFlow] call has ended and all work in
// the tagged flow has completed. Semantics as in [FlowKey.FollowUp].
func (t FlowTag) FollowUp(h FlowTagFollowUp) FlowOption {
	if t.id == nil {
		panic("streampool: FollowUp called on a zero FlowTag; mint with NewFlowTag")
	}
	if h == nil {
		panic("streampool: FollowUp called with a nil handler")
	}
	return FlowOption{kind: flowOptFollowUp, id: t.id, fn: func(ctx context.Context, _ any) error {
		return h.Do(ctx)
	}}
}

// FollowUpFn is [FlowTag.FollowUp] sugar over a plain function.
func (t FlowTag) FollowUpFn(fn func(ctx context.Context) error) FlowOption {
	if fn == nil {
		panic("streampool: FollowUpFn called with a nil function")
	}
	return t.FollowUp(FlowTagFollowUpFunc(fn))
}

// Infuse returns a [FlowOption] that marks the flow with t as bare presence: no
// value, no follow-up lifetime. Inside the [WithFlow] call and everywhere downstream —
// across fan-ins, since presence is DAG-scoped — [FlowTag.InFlow] reports t, so a
// body can ask "am I part of this flow?" without anyone registering a hook. It
// complements [FlowTag.FollowUp] (presence plus a lifetime); a flow may carry
// both, and [FlowTag.Suppress] clears either from a subtree.
func (t FlowTag) Infuse() FlowOption {
	if t.id == nil {
		panic("streampool: Infuse called on a zero FlowTag; mint with NewFlowTag")
	}
	return FlowOption{kind: flowOptInfuse, id: t.id}
}

// FlowFollowUp returns a [FlowOption] registering h to run once at the flow's true
// end — after the registering [WithFlow] call ends and all work in the flow, across any
// aggregation, has completed. It is the anonymous, DAG-scoped follow-up: it mints
// a fresh unnamed identity per call, so — unlike a [FlowTag] follow-up — it can be
// neither queried with InFlow nor cleared with Suppress; reach for it when you
// just want "run this at the end" with no name to bind. Being DAG-scoped it
// crosses funnel fan-ins, like a tag's follow-up. See docs/decisions/flow-design.md.
//
// A follow-up of any kind belongs to the place where it is registered.
//
// Registered with a context of a scope (see [Run]), it is work of that scope. It runs on a
// worker, which may be after the call that ended the flow has returned; at the end of a
// [WithFlow] in a task or a flush, it runs there before WithFlow returns. The scope does not
// end before it, and its error goes to a drain. What it submits goes to the scope's
// default wave, wherever the flow ended. The wave of the work that ended the flow waits for the follow-up, but not
// for what that submits. A submit with In to a wave that is already done returns
// [ErrWaveDone]: if a wave has to wait for what a follow-up submits to it, use [Wave.Pin].
// Submits return ErrWaveDone also if the flow, held by a pin, ended
// after the scope or in another one. The follow-up of a flow that outlives the scope runs
// where the flow ends.
//
// Registered outside any scope, it is for the caller's own ends, such as to end a trace
// span. A submit from it panics, but it may open a scope. If the flow ends outside any scope
// too, it runs there, and that call returns its error. A context from [PinFlow] or
// [HoldFlow] is outside any scope; to register in a scope with such a flow, use the scope's
// context and [ContinueFlow].
//
// The number of follow-ups that run at once is not limited: many that wait have a goroutine
// each.
func FlowFollowUp(h FlowTagFollowUp) FlowOption {
	if h == nil {
		panic("streampool: FlowFollowUp called with a nil handler")
	}
	return FlowOption{kind: flowOptFollowUp, id: &flowIdentity{kind: flowFollowUpIdent},
		fn: func(ctx context.Context, _ any) error {
			return h.Do(ctx)
		}}
}

// FlowFollowUpFn is [FlowFollowUp] sugar over a plain function.
func FlowFollowUpFn(fn func(ctx context.Context) error) FlowOption {
	if fn == nil {
		panic("streampool: FlowFollowUpFn called with a nil function")
	}
	return FlowFollowUp(FlowTagFollowUpFunc(fn))
}

// Suppress returns a [FlowOption] that stops k's INHERITED bundle at the
// boundary of the [WithFlow] call: inside the call the key reads absent, and work dispatched
// there takes no refs on the bundle's follow-ups — so a suppressed subtree
// cannot delay their nominal end. Suppression applies to the inherited set
// only; a Value or FollowUp for the same key in the same call registers
// fresh, regardless of option order.
func (k FlowKey[V]) Suppress() FlowOption {
	if k.id == nil {
		panic("streampool: Suppress called on a zero FlowKey; mint with NewFlowKey")
	}
	return FlowOption{kind: flowOptSuppress, id: k.id}
}

// Suppress returns a [FlowOption] that stops t's inherited presence and
// follow-up refs at the boundary of the [WithFlow] call. Semantics as in [FlowKey.Suppress].
func (t FlowTag) Suppress() FlowOption {
	if t.id == nil {
		panic("streampool: Suppress called on a zero FlowTag; mint with NewFlowTag")
	}
	return FlowOption{kind: flowOptSuppress, id: t.id}
}

// Disconnect returns a [FlowOption] that disconnects the [WithFlow] call from
// everything registered so far: the working rider set — the inherited chain
// plus any options listed before it — is dropped, values AND tags, a stricter
// cut than a funnel fan-in (which keeps all tags). The
// causal flow itself continues (work dispatched inside still descends from
// this call; cancellation still rides ctx ancestry); only riders are
// dropped. Options apply left to right, each a nested layer (see [WithFlow]),
// so Disconnect is normally listed FIRST: options after it add to the fresh
// set; a Value before it is shadowed, and a follow-up before it still
// registers and fires at the end of the call as an empty flow. Per-identity
// [FlowKey.Suppress]/[FlowTag.Suppress] are its targeted counterparts.
func Disconnect() FlowOption {
	return FlowOption{kind: flowOptDisconnect}
}

// ContinueFlow returns a [FlowOption] that puts the flow of a pinned context in place of
// the current one: the call shows its values and tags, and work dispatched there
// carries them. Everything else stays that of the context given to [WithFlow]: the wave,
// the permits and the cancellation. An accumulator that holds items back can so handle
// each one later under its own flow:
//
//	item.flow = streampool.PinFlow(ctx) // at the submit
//
//	err := streampool.WithFlow(ctx, func(ctx context.Context) error {
//		return errors.Join(handle(ctx, item), streampool.UnpinFlow(item.flow))
//	}, streampool.ContinueFlow(item.flow))
//
// pinned is what [PinFlow] or [HoldFlow] returned, or a context made from that;
// ContinueFlow panics on any other. It must be valid when WithFlow is called. The call
// carries the flow until it ends, so the pin may be released within it, as above. A
// follow-up that waited only for the pin is then due at the end of the call, and the wave
// of ctx waits for it.
//
// Like [Disconnect], it drops what the options before it have added.
func ContinueFlow(pinned context.Context) FlowOption {
	m, ok := metaFromContext(pinned)
	if ok {
		m.vetNotExpiredPin()
		_, held := m.selfCtx.(*heldFlowCtx)
		ok = held || m.pin.Load() == pinLive
	}
	if !ok {
		panic("streampool: ContinueFlow requires a context from PinFlow or HoldFlow")
	}
	return FlowOption{kind: flowOptContinue, val: pinned}
}

// WithFlow runs body inline on the calling goroutine with a context whose
// flow rider set is the ambient one modified by opts. Options apply LEFT TO
// RIGHT, one nested layer each — an option list is sugar for nested WithFlow
// calls, the first option outermost: a later Value shadows an earlier
// sibling, Suppress filters the set as built so far, and Disconnect drops it
// (so Disconnect is normally listed first). It is a plain function call, not
// a dispatched work item: no wave membership, no permits, no backpressure; a
// panic in body propagates (the framework never recovers); body's error is
// returned verbatim, joined with those of follow-ups only outside a scope (see
// [FlowFollowUp]). With no options the call degenerates to body(ctx).
//
// The ctx parameter is execution ancestry — cancellation for work dispatched
// inside rides it, and ambient riders are inherited from it. A request ctx
// belongs in a rider instead (requestCtx.Value(r.Context())): a flow value is
// consultative data, never a parent of framework context derivation.
//
// The ctx passed to body is valid for the duration of the call, like any
// body ctx. Work dispatched inside the call captures the rider set at
// dispatch, so it is unaffected by the call ending.
//
// WithFlow is optional: flows always exist, and every bare Submit extends one
// with the ambient (possibly empty) rider set. Most programs never call it.
// See docs/decisions/flow-design.md.
func WithFlow(ctx context.Context, body func(context.Context) error, opts ...FlowOption) (err error) {
	if body == nil {
		panic("streampool: WithFlow called with a nil body")
	}
	if len(opts) == 0 {
		return body(ctx)
	}

	src, _ := metaFromContext(ctx)
	// The call's meta owns the chains that buildFlowRiders returns.
	m := newSealedCtxMeta()
	if src != nil {
		src.vetNotExpiredPin()
		m.inheritFlow(src)
		m.wave = src.wave
		m.followUp, m.home = src.followUp, src.home
	}
	//nolint:contextcheck // an inline fire roots its own ctx
	created := m.buildFlowRiders(opts)
	riders := m.riders

	// The call's meta clones the ambient meta (when there is one) so it is
	// transparent to everything but the rider chain: wave resolution, the
	// permit chain (parent link; held stays nil so currentHeldPermit walks
	// through), reentrancy typing, and the execution environment all behave
	// exactly as they would on ctx itself. At top level (no ambient meta) the
	// remaining fields stay zero: wave nil (ambient dispatch still requires
	// op.In), ctxType top-level, exEnv nil (minted by the dispatch path).
	//
	// The meta and its ctxpool child are POOLED and released at return
	// (docs/decisions/flow-rider-chain.md, "Pooling summary"): the ctx of the call is
	// call-scoped like every framework-provided ctx, so retaining one past
	// WithFlow's return is undefined — dispatched work carries its own body meta
	// and never resolves the call's meta THROUGH the ctx. Bodies dispatched in the
	// call do ref-pin the meta as their parent, so recycling waits on the
	// unrefMeta cascade when they outlive the call. The release is registered
	// FIRST among the trailing defers so it runs LAST — after the releases below,
	// whose follow-ups root their own metas and never read the call's ctx.
	if src != nil {
		m.parent = src
		refMeta(src)
		m.ctxType = src.ctxType
		m.upward = src.upward
		m.executionEnvironment = src.executionEnvironment
	}
	flowCtx := metaCtxPool.WithValue(ctx, m)
	m.selfCtx = flowCtx
	defer func() {
		unrefMeta(m)
		nodeUnref(riders) // release the head ref of the call's meta (cascades if last)
	}()

	if len(created) > 0 {
		// Release the call's ref on each instance this call registered, in
		// REVERSE registration order (LIFO — innermost first, defer-like). The
		// release that reaches zero fires the follow-up, here or on a worker (see
		// flowInstance.runAtCall). Reverse order gives the LIFO
		// firing sequence directly when the flow is already quiescent; the
		// inner-holds-outer refs enforce it when work is still outstanding.
		// Deferred so a panicking body still releases. Inherited instances hold no
		// ref of the call: the enclosing carrier's ref covers this extent.
		//
		// An error returned here joins WithFlow's return, body error FIRST (err
		// already holds it), then follow-ups in this LIFO order (innermost first).
		//nolint:contextcheck // an inline fire runs on the caller's own frame
		defer func() {
			// The call's meta is the fire's carrier (its own release is the
			// outermost defer, so it is still alive here).
			slices.Reverse(created)
			unrefAll(created, true, nil, m, &err)
		}()
	}

	err = body(flowCtx)
	return err
}

// flowRiderNode is one binding on the flow rider chain: a single identity's
// value and/or its follow-up instance, inlined (no backing slice). The chain is
// walked head→next on read; the head is shared by pointer along the causal
// dispatch chain, so a registering WithFlow allocates only the nodes for its own
// additions and links them ahead of the inherited head. A node is immutable once
// published — reads need no synchronization — so a modification (register /
// suppress / sever) produces fresh nodes and leaves the old ones intact for
// everything still pointing at them.
type flowRiderNode struct {
	id     *flowIdentity  // the key or tag this binding is under
	val    any            // the key's value, when hasVal
	hasVal bool           // distinguishes a value binding from a follow-up-only node
	inst   *flowInstance  // the follow-up instance, when this binding registered one
	next   *flowRiderNode // the enclosing chain (toward the root); nil at a flow root
	// itemOf marks a value that arrived with the item of an accumulate that opened a scope:
	// it is that scope's itemMark, and the value stays inside the scope (see runScope.open).
	// Zero for all others.
	itemOf uint64
	// tags has the tags of a group, as a list of nodes of which this one has a reference
	// (see instanceFlow.tags). It is for a node of groupIdentity, whose inst is the group.
	tags *flowRiderNode
	// StrongRefCounter counts the holders of THIS node (embedded, promoting AddRef/RefCount): a node
	// OWNS its next, a carrier or meta whose head is this node owns it, and a follow-up instance
	// sharing its enclosing head takes an AddRef. At zero the node recycles, releasing the ref it
	// owned on next and cascading. Distinct from flowInstance.count, which drives firing: a deep
	// node sees only ONE owner per nested WithFlow call regardless of that call's carrier count, so
	// node refs cannot detect an instance's quiescence. a64 (no generation): every holder is strong.
	omnipool.StrongRefCounter
}

// flowRiderNodePool recycles rider nodes. A node is immutable but for its reference count, so a
// recycled node is fully re-stamped by newRiderNode on its next borrow.
var flowRiderNodePool = omnipool.ForRefCounted[flowRiderNode]()

// Reset makes the node ready to reuse. It clears the fields but must NOT release next: this
// node's ownership of its successor is unwound iteratively by the release cascade, not here.
func (n *flowRiderNode) Reset() {
	n.id = nil
	n.val = nil
	n.hasVal = false
	n.inst = nil
	n.next = nil
	n.itemOf = 0
	n.tags = nil
}

// newRiderNode draws a node from the pool with its owner reference armed and CONSUMES the
// caller's reference to next, moving it into n.next: the node now owns its tail, and no
// separate reference is taken. To point at a next the caller does not exclusively own (a shared
// tail), nodeRef it first and pass the clone. The returned node is a single owning reference.
func newRiderNode(
	id *flowIdentity, val any, hasVal bool, inst *flowInstance, next *flowRiderNode,
) *flowRiderNode {
	n := flowRiderNodePool.Get()
	n.id = id
	n.val = val
	n.hasVal = hasVal
	n.inst = inst
	n.next = next // consumes the caller's reference to next
	return n
}

// nodeRef takes an ADDITIONAL reference on n to share it with another owner (nil-safe). The
// node must already be owned (refs >= 1), so this clones a live reference (AddRef).
func nodeRef(n *flowRiderNode) {
	if n != nil {
		n.AddRef()
	}
}

// nodeUnref releases one reference on n; the release that recycles n cascades the drop down its
// next chain (each recycled node releases the ref it OWNED on its successor). Iterative: next is
// copied out before Release, since a recycled node is off-limits (possibly already reused).
func nodeUnref(n *flowRiderNode) {
	for n != nil {
		next, tags := n.next, n.tags
		if !flowRiderNodePool.Release(n) {
			return
		}
		nodeUnref(tags) // these have none themselves
		n = next
	}
}

// copyOnto returns a copy of n with inst for its follow-up. It consumes the caller's
// reference to next, as newRiderNode does.
func (n *flowRiderNode) copyOnto(inst *flowInstance, next *flowRiderNode) *flowRiderNode {
	c := newRiderNode(n.id, n.val, n.hasVal, inst, next)
	c.itemOf = n.itemOf
	nodeRef(n.tags)
	c.tags = n.tags
	return c
}

// rebuild walks head down to stop (exclusive), keeping each node keep accepts
// (with next rewired past the dropped nodes) and skipping the rest, then links
// the kept prefix onto stop (shared, untouched). stop == nil walks to the root.
// Because a node is one binding, keep is a whole-node predicate — no in-node
// filtering, no splitting. Cold path (suppression); the
// kept nodes are copied so the shared originals are never mutated.
func rebuild(head, stop *flowRiderNode, keep func(*flowRiderNode) bool) *flowRiderNode {
	var kept []*flowRiderNode
	for n := head; n != stop; n = n.next {
		if keep(n) {
			kept = append(kept, n)
		}
	}
	// The kept prefix will OWN a reference on the shared stop tail (or the returned stop itself
	// when nothing is kept), so take one; each newRiderNode then consumes the running out.
	out := stop
	nodeRef(out)
	for i := len(kept) - 1; i >= 0; i-- {
		k := kept[i]
		out = k.copyOnto(k.inst, out)
	}
	return out
}

// buildFlowRiders derives a fresh chain head by folding the options over the
// inherited chain LEFT TO RIGHT — an option list is sugar for nested WithFlow calls,
// one layer per option, the first option outermost. Additive options (Value, FollowUp,
// Infuse) prepend a node, so a later option under the same identity shadows an
// earlier one exactly as an inner call shadows an outer (nearest-wins walk).
// Subtractive options act on the chain AS BUILT SO FAR: Suppress filters its
// identity out (inherited or earlier-sibling alike), Disconnect drops the
// whole working chain. Options before a Disconnect are therefore shadowed —
// well-defined nonsense for a Value, while an earlier follow-up still
// registers: its instance keeps the call's ref, gains no carriers from the
// body (which runs under the post-Disconnect layer), and fires at the end of the call
// as an empty flow — the nesting equivalence's answer, conservation-sound.
//
// A follow-up's node bundles its own captured value (the explicit argument —
// no ambient settling), and its fire's enclosing set is node.next: the
// bindings layered before it, its own binding peeled by construction (the
// value arrives as the follow-up's argument instead). Returns the instances
// THIS call created or continued ([ContinueFlow]) — the caller holds one ref on each, that of the
// call, released at its end; inherited instances take no such ref (the enclosing carrier's
// ref covers this call's extent).
//
// If cm is split, every layer goes on both of its chains. A follow-up's enclosing
// chain is that of riders: it is what the work of the call carries. Its node in reads
// has no references for it, and needs none while the call lasts.
func (cm *ctxMeta) buildFlowRiders(opts []FlowOption) (created []*flowInstance) {
	// Validate before building — a mid-build panic must not leak nodes.
	for i := range opts {
		switch opts[i].kind {
		case flowOptValue, flowOptFollowUp, flowOptInfuse, flowOptSuppress, flowOptDisconnect, flowOptContinue:
		default:
			panic("streampool: invalid (zero) FlowOption passed to WithFlow")
		}
	}

	// riders starts as the (shared) ambient chain; take an owning reference on it, as cm has
	// one on reads, so that the built chains are single owning references. Prepends CONSUME a
	// head (moving it into the new node's next); replace disposes it.
	nodeRef(cm.riders)

	push := func(id *flowIdentity, val any, hasVal bool, inst *flowInstance) {
		cm.riders = newRiderNode(id, val, hasVal, inst, cm.riders)
		if cm.split {
			cm.reads = newRiderNode(id, val, hasVal, inst, cm.reads)
		}
	}

	// replace swaps a working chain for a rebuilt (or empty) one, disposing of the previous
	// structure: dropping head's owner reference recycles the nodes it exclusively holds, and
	// the cascade stops at the first node someone else still holds — an ambient carrier's ref,
	// or an earlier follow-up's enclosing pin (whose snapshot legitimately outlives the swap,
	// freed at its fire). nh is a fresh owning reference.
	replace := func(head **flowRiderNode, nh *flowRiderNode) {
		nodeUnref(*head)
		*head = nh
	}

	// mint creates a follow-up instance layered on the chain so far: enclosing
	// = head (node.next once its own node links ahead), an inner-holds-outer
	// ref on every instance already on that chain (released when its single
	// fire completes, so an outer waits for this whole subtree — LIFO), and
	// one ref of the call, released at its end.
	mint := func(o *FlowOption, fn func(context.Context, any) error, definitional bool) {
		in := flowInstancePool.Get()
		in.fn = fn
		in.home = cm.defaultWave()
		in.definitional = definitional
		if definitional {
			in.id = o.id // reaches the tag\'s mergeMu for coalescing at count→0 (CP-R6b)
		}
		in.count.Store(1) // the registering call\'s ref, released at its end
		in.val = o.val    // the option\'s own captured value (nil for a tag / valueless key)
		in.enclosing = cm.riders
		nodeRef(in.enclosing) // hold the enclosing chain alive for the fire (freed at fire-complete)
		for n := cm.riders; n != nil; n = n.next {
			if n.inst != nil {
				n.inst.ref()
				in.holds = append(in.holds, n.inst)
			}
		}
		push(o.id, o.val, o.hasVal, in)
		created = append(created, in)
	}

	for i := range opts {
		o := &opts[i]
		switch o.kind {
		case flowOptValue:
			push(o.id, o.val, true, nil)
		case flowOptFollowUp:
			mint(o, o.fn, false)
		case flowOptInfuse:
			if o.id.definitionalFn == nil {
				// Presence-only marker so InFlow reports the tag.
				push(o.id, nil, false, nil)
				continue
			}
			// A DEFINITIONAL tag\'s infusion mints its identity-bound follow-up —
			// once per flow: if an instance for this id is already on the chain
			// (an enclosing infusion, or an earlier one this call), infusion is
			// idempotent — reuse it, mint nothing.
			has := cm.riders.ownFollowUp(o.id)
			switch {
			case has == nil:
				mint(o, o.id.definitionalFn, true)
			case cm.split:
				// The instance may have it from another item or its scope.
				cm.reads = newRiderNode(o.id, nil, false, has, cm.reads)
			}
		case flowOptSuppress:
			keep := func(n *flowRiderNode) bool { return n.id != o.id }
			replace(&cm.riders, rebuild(cm.riders, nil, keep))
			replace(&cm.reads, rebuild(cm.reads, nil, keep))
			created = suppressInGroups(cm.riders, o.id, created)
			created = suppressInGroups(cm.reads, o.id, created)
		case flowOptDisconnect:
			replace(&cm.riders, nil)
			replace(&cm.reads, nil)
		case flowOptContinue:
			pinned, _ := metaFromContext(o.val.(context.Context)) //nolint:forcetypeassert // see ContinueFlow
			pinned.vetNotExpiredPin()
			chain := pinned.flow()
			nodeRef(chain)
			replace(&cm.riders, chain)
			replace(&cm.reads, nil)
			if cm.split {
				nodeRef(chain)
				cm.reads = chain
			}
			// The call's refs are released in reverse, and those of a chain have to
			// go from its head to its tail (see buildFireChain).
			first := len(created)
			for n := chain; n != nil; n = n.next {
				if n.inst != nil {
					n.inst.ref()
					created = append(created, n.inst)
				}
			}
			slices.Reverse(created[first:])
		}
	}

	return created
}
