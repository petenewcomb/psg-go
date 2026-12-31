// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"

	"github.com/petenewcomb/streampool/internal/omnipool"
	"github.com/petenewcomb/streampool/internal/workq"
)

// flowInstance is the lifetime identity behind one FollowUp registration
// (docs/decisions/flow-design.md, "Lifetime semantics"). Instances are fully
// internal — no user handle exists; the minted key/tag is only the shaping
// identity. One instance is created per FollowUp option per WithFlow call,
// and its reference count tracks the carriers of that registration:
//
//   - +1 held by the registering WithFlow call from entry to exit (the lexical cover
//     that makes the attach window race-free — parent-covers-children);
//   - +1 per work item whose body ctx was borrowed under a rider set
//     containing the instance (taken at dispatch inside borrowBodyContext,
//     released at completion inside releaseBodyContext);
//   - +1 per ENCLOSING instance held by each inner (later-registered) instance
//     from registration until the inner's single fire completes (holds below) —
//     the peel that makes an outer follow-up wait for the whole nested subtree.
//
// The follow-up fires EXACTLY ONCE, when the count reaches zero (a single
// atomic transition — one winner). Its own rider is PEELED by construction — its
// binding lives on its own chain node and the fire carries node.next (enclosing
// below) — so its dispatches cannot re-reference it: nothing re-fires it, and
// re-extending the flow under its identity is an explicit re-stamp inside the
// body. The fire carries the ENCLOSING chain (enclosing), so its extensions hold
// the outer instances — which is why an outer cannot reach zero (cannot fire)
// until this instance's fire and everything it spawned have drained (LIFO nesting).
type flowInstance struct {
	// fn is the type-erased user follow-up (FlowKey/FlowTag.FollowUp wrap the
	// typed handler into this shape). It receives the bundle value (val below)
	// and returns the follow-up's error.
	fn func(ctx context.Context, value any) error
	// val is the bundle value passed to fn — the key's value, or nil for a tag
	// or a valueless key. Captured at registration (buildFlowRiders).
	val any
	// enclosing is the ENCLOSING rider chain the fire ctx carries: the node.next
	// below this instance's own node — the values and follow-up instances
	// registered before it (this instance PEELED by construction, its value
	// delivered as fn's argument instead). fn's dispatches inherit it, so they hold
	// the outer instances — the nested-lifetime coupling — while never
	// re-referencing this instance.
	enclosing *flowRiderNode
	// holds is the enclosing instances this (inner) instance references from
	// registration until its fire completes, released in fire(). Bridges the gap
	// before the fire's own fnRiders ref takes over, so an outer never reaches
	// zero out from under a not-yet-fired inner regardless of unref order.
	holds []*flowInstance
	// definitional marks an instance minted for a tag's DEFINITIONAL follow-up
	// (bound at NewFlowTag): one per flow, found-by-id on the chain walk so repeated
	// infusion is idempotent, and (CP-R6b) the coalescing target at a fan-in.
	definitional bool
	// id is the tag identity behind a definitional instance — nil for every other
	// instance. It reaches id.mergeMu (the per-tag coalescing lock) at count→0, and
	// id.definitionalFn is what fn already wraps. Set at buildFlowRiders.
	id *flowIdentity
	// home is the default wave of the scope where the follow-up was registered, or empty if
	// that was outside any scope. What the follow-up submits goes there by default. It is
	// weak: a flow does not keep a scope alive.
	home Wave
	// shared is this definitional instance's node in the coalescing union-find
	// hierarchy (CP-R6b), nil until it first merges with an independent flow's
	// instance at a funnel. While nil the instance fires on its own count→0 (the
	// common case); once set, count→0 instead derefs the shared tree and the fire
	// happens once, at the component root. Read/written only under id.mergeMu.
	shared *sharedNode
	// group makes the instance a group of others, with no follow-up of its own; the fields
	// above are then empty.
	group *flowGroup
	count atomic.Int64
}

// flowInstancePool recycles flowInstance values. A follow-up fires exactly once
// at count→0 (CP-F6), and retaining the ctx of a WithFlow call is undefined, so after the fire
// no live chain can reference the instance again — it is recycled
// generation-free at fire completion, needing no ABA guard
// (docs/decisions/flow-rider-chain.md, "Pooling summary").
var flowInstancePool = omnipool.For[flowInstance]()

// Reset zeroes the instance for reuse. It is the omnipool recycle hook, used
// instead of a plain struct copy because count (atomic.Int64) carries noCopy.
func (in *flowInstance) Reset() {
	in.fn = nil
	in.val = nil
	in.enclosing = nil
	in.holds = nil
	in.definitional = false
	in.id = nil
	in.home = Wave{}
	in.shared = nil
	in.group = nil
	in.count.Store(0)
}

// ref takes one carrier reference. The caller must be covered by a live
// reference: at zero the flow has ended, and the instance has fired or is
// firing and may be recycled, so a ref from zero is a misuse, caught rather
// than allowed to fire the follow-up again.
func (in *flowInstance) ref() {
	if in.count.Add(1) <= 1 {
		panic("streampool: flow instance ref after its end")
	}
}

// buildFireChain assembles, AT THE COUNT→0 DISPATCH, the rider chain the fire
// runs under as the carrier's continuation: the carrier chain minus the fired
// binding (F6: no re-fire, no self-presence), with the fire's own refs already
// taken. It MUST run at the dispatch site, not at fire-run, because cover for
// instance refs is positional and momentary: every release walk
// (flowUnrefRiders, the LIFO loop at the end of WithFlow, the holds cascade) drops its
// instance refs in chain order head→tail, so when the fired binding's node
// triggers this call, the walker's refs on the SUFFIX (below the fired node)
// are still held — those instances are provably alive and safely re-ref'd —
// while PREFIX instances (above it: bindings the carrier acquired after this
// registration) may already have fired and recycled in the same walk. Prefix
// nodes are therefore copied VALUE-ONLY (id + val kept for reads, inst
// dropped): the fire still sees post-registration values and tag presence,
// but neither pins nor re-fires prefix follow-ups.
//
// Fired-binding matching is by instance, or by tag identity for a
// definitional instance — and ALL matching nodes are peeled, not just one: a
// fan-in union chain carries one node per coalesced leaf instance of the same
// tag (R6b), all of them one fired component, and any of them other than the
// one that closed the component may already be a stepped-aside, recycled
// instance. The partition point is therefore the DEEPEST matching node: the
// component's closing ref cannot be released later than it in the walk, so
// everything below it is still walk-covered and safely shared+ref'd, while
// everything above it — including live non-matching bindings between the
// closing node and the deepest match — is conservatively value-only. (The
// conservatism only costs lifetime pinning: a fire-dispatched body does not
// extend such a sibling's flow. Observability must not delay fires — same
// trade as the flush pin.)
//
// No match, or a nil chain, is a follow-up that something else than a node of the chain
// held to the end: the group of a funnel instance, or another branch of a coalesced
// component. It goes on from its registration, with the enclosing chain, whose instances
// its holds cover (docs/plan/funnel-follow-ups.md).
//
// The returned head carries one node ref (the fire meta's) and one instance
// ref per suffix follow-up — exactly what releaseBodyContext releases at fire
// end (value-only prefix nodes have no inst and are skipped by
// flowUnrefRiders).
func buildFireChain(chain *flowRiderNode, fired *flowInstance) *flowRiderNode {
	matches := func(n *flowRiderNode) bool {
		if fired.definitional {
			return n.id == fired.id
		}
		return n.inst == fired
	}
	var target *flowRiderNode // deepest matching node
	for n := chain; n != nil; n = n.next {
		if matches(n) {
			target = n
		}
	}
	if target == nil {
		nodeRef(fired.enclosing)
		flowRefRiders(fired.enclosing)
		return fired.enclosing
	}
	suffix := target.next
	flowRefRiders(suffix) // covered: the walker's suffix refs are still held here
	// Rebuild above target: peel every matching node, value-only copies for the rest (recursion
	// depth = chain length, short by construction). Each copy CONSUMES its rebuilt next, and the
	// base case takes one owning reference on the shared suffix tail, so the result is a single
	// owning reference.
	var rebuild func(n *flowRiderNode) *flowRiderNode
	rebuild = func(n *flowRiderNode) *flowRiderNode {
		if n == target {
			nodeRef(suffix) // the rebuilt chain owns a reference on the shared suffix
			return suffix
		}
		if matches(n) {
			return rebuild(n.next) // a coalesced sibling node of the fired binding
		}
		return n.copyOnto(nil, rebuild(n.next))
	}
	return rebuild(chain)
}

// fireChain is buildFireChain for a follow-up that carrier, or a group it had, held last.
func (in *flowInstance) fireChain(carrier *ctxMeta, member bool) *flowRiderNode {
	if member {
		return buildFireChain(nil, in)
	}
	return buildFireChain(carrier.riders, in)
}

// unref releases one carrier; the release that reaches zero fires the follow-up
// EXACTLY ONCE, as work of a scope on a worker if there is a scope to wait for it
// (docs/plan/follow-ups.md). atCall selects between the two kinds of site:
//   - true: a user's call ends the flow (WithFlow's exit, UnpinFlow, a hold's cancel).
//     See runAtCall. The error is that of a follow-up that ran here for lack of a scope.
//     wave is not used.
//   - false (work-item or fire completion): those paths run inside Free/release
//     machinery where user code must not run (an fn draining its wave would deadlock).
//     wave is the finishing item's wave. Returns nil: the fire is async.
//
// carrier is the meta whose release dropped this ref — the fire, if this is
// the final ref, runs as that carrier's CONTINUATION (driver-contexts.md,
// "Fire: the last carrier's continuation"): its riders are the carrier's chain
// minus the fired binding. Every count→0 site passes it from a synchronous
// safe point where the carrier's owner ref is still held (rider release
// precedes the meta release at every site), so the dispatch pin on it is
// sound. There always is one: work freed without executing still has a
// context (a skim item's submit meta).
func (in *flowInstance) unref(atCall bool, wave *waveImpl, carrier *ctxMeta) (err error) {
	switch {
	case !in.drop():
		return nil
	case in.group != nil:
		in.endGroup(atCall, wave, carrier, &err)
		return err
	}
	return in.end(atCall, wave, carrier, false)
}

// drop releases one reference and reports whether it was the last.
func (in *flowInstance) drop() bool {
	n := in.count.Add(-1)
	if n < 0 {
		panic("streampool: flow instance unref with no outstanding reference")
	}
	return n == 0
}

// end is the part of unref for the last reference on a follow-up. member says that a group
// had it: the follow-up then goes on from its registration and not from the carrier, and
// it never runs in place where a worker can have it, as others of the group would wait.
func (in *flowInstance) end(atCall bool, wave *waveImpl, carrier *ctxMeta, member bool) error {
	if in.definitional {
		// A definitional instance may have coalesced with independent flows'
		// instances at a funnel (CP-R6b). If so, its count→0 is not its own fire: it
		// derefs the shared component and only the branch that closes the component
		// fires — once. coalesceAtZero returns false when this branch merely stepped
		// aside (it already released its enclosing chain and recycled itself); true
		// when this branch runs the single fire (with the component's accumulated
		// holds adopted onto in.holds) or when it never merged at all.
		if !in.coalesceAtZero() {
			return nil
		}
	}
	if atCall {
		return in.runAtCall(carrier, member)
	}
	// Keep the wave alive across the hop with the CONDITIONAL pin: the triggering
	// item's own work reference has not yet dropped (every count→0 site releases
	// riders before its owner ref), so the count is nonzero and no Flushing→Done
	// claim (wavestate.ClaimZero) can be in flight — the pin must succeed. A plain
	// IncrementReference would resurrect a claimed count silently if that ordering
	// invariant were ever broken; failing loudly here is the tripwire that keeps
	// it honest.
	if !wave.state.TryIncrementReference() {
		panic("streampool: flow fire dispatched against a wave already committed to Done " +
			"(a count→0 site dropped its owner reference before its riders)")
	}
	// A carrier from another wave is a framework bug.
	if carrier.wave != wave {
		panic("streampool: async flow fire whose carrier belongs to another wave")
	}
	wave.AddRef() // live: the reference above keeps the wave from Done
	in.dispatch(wave, carrier, member)
	return nil
}

// runAtCall runs the follow-up of a flow that a user's call has ended. In a task or a
// flush it runs in place, since that goroutine is a worker's. Elsewhere the goroutine may
// be the pump of a scope, and a worker runs it, for the carrier's wave if it has one and
// else for the default wave of the scope of the registration. If neither can take it any
// more, or there is none, it runs in place, and the error is returned.
func (in *flowInstance) runAtCall(carrier *ctxMeta, member bool) error {
	if !member && carrier.mayRunFollowUps() {
		return in.runInPlace(carrier, member, routeFollowUpErr(carrier.wave))
	}
	if wv := carrier.wave; wv != nil && wv.state.TryIncrementReference() {
		wv.AddRef()
		in.dispatch(wv, carrier, member)
		return nil
	}
	if in.home.h.Empty() {
		return in.runInPlace(carrier, member, nil)
	}
	if wv, ok := in.home.h.Get(); ok {
		if wv.state.TryIncrementReference() {
			in.dispatch(wv, carrier, member)
			return nil
		}
		wavePool.Release(wv)
	}
	return in.runInPlace(carrier, member, nil)
}

// mayRunFollowUps reports whether a follow-up may run in place under cm: on a worker, and
// not in an accumulate, whose instance would wait for it.
func (cm *ctxMeta) mayRunFollowUps() bool {
	if _, worker := cm.executionEnvironment.(*workerExEnv); !worker || cm.wave == nil {
		return false
	}
	for m := cm; m != nil && m.ctxType == funnelContext; m = m.syncParent() {
		if m.accum.flush {
			return true
		}
		if m.accum.queue != nil {
			return false
		}
	}
	return true
}

// runInPlace runs the follow-up on the caller's own frame, in the carrier's position: its
// wave (and so scope), type, exEnv, and whether it is a permit root (the meta of a WithFlow call
// inside a body is not, so the fire's parks find the body's permits; a pin or hold meta is). The
// carrier is still referenced, so the fire has a meta of its own. Its ctx roots at
// Background: a fire is end-of-flow work, shielded from cancellation by design (see
// flowFireWork.Run). It returns the error if onErr is nil.
func (in *flowInstance) runInPlace(
	carrier *ctxMeta, member bool, onErr func(context.Context, error),
) error {
	riders := in.fireChain(carrier, member) // refs pre-taken
	ctx, m := newBorrowedMeta(context.Background(), carrier.parent, carrier.wave, carrier.ctxType)
	m.executionEnvironment = carrier.executionEnvironment
	m.permitRoot = carrier.permitRoot
	m.riders = riders // refs arrive with the chain (released by runFire's releaseBodyContext)
	in.mark(m)
	defer in.fired()
	return in.runFire(ctx, true, carrier.wave, onErr)
}

// mark makes m the meta of the follow-up.
func (in *flowInstance) mark(m *ctxMeta) {
	m.fire = true
	m.followUp, m.home = true, in.home
}

// dispatch hands the follow-up to a worker as work of wave. It takes over two references
// of the caller on wave: one on its state, so that the wave is not done before the
// follow-up is, and one on the object. The error goes to the wave's errSink.
//
// It pins the carrier meta (and, via the cascade, its whole parent chain) until the fire
// completes — the driver chain stays walkable DURING the fire, by design — and builds the
// fire's rider chain NOW, at the synchronous safe point where suffix cover still holds
// (see buildFireChain). The chain crosses to the fire with its refs already taken.
func (in *flowInstance) dispatch(wave *waveImpl, carrier *ctxMeta, member bool) {
	wk := flowFireWorkPool.Get()
	wk.Init()
	wk.inst = in
	wk.wave = wave
	refMeta(carrier)
	wk.carrierMeta = carrier
	wk.fireRiders = in.fireChain(carrier, member)
	defaultPool.ForceFresh(wk)
}

// routeFollowUpErr returns what gives a follow-up's error to wave.
func routeFollowUpErr(wave *waveImpl) func(context.Context, error) {
	return func(bodyCtx context.Context, fnErr error) {
		fnErr = newHandlerError(bodyCtx, 0, fnErr)
		ctx, meta := wave.ctxMeta(bodyCtx)
		if _, e := flowErrSink.submit(ctx, meta, struct{}{}, fnErr, Forever); e != nil && ctx.Err() == nil {
			panic(fmt.Sprintf("streampool: unexpected error routing follow-up error: %v", e))
		}
	}
}

// fired recycles in after its one fire: its count is 0 forever, and no reader
// remains.
func (in *flowInstance) fired() {
	nodeUnref(in.enclosing) // the instance's own enclosing ref
	flowInstancePool.Release(in)
}

// unrefAll releases one reference on each instance of ins, in order, and joins
// the errors that unref returns to *err. If one of those panics or
// calls runtime.Goexit, the rest are still released.
//
//nolint:gocritic // err is a pointer so that the errors reach the caller also in a panic
func unrefAll(ins []*flowInstance, atCall bool, wave *waveImpl, carrier *ctxMeta, err *error) {
	defer func() {
		if len(ins) > 0 {
			unrefAll(ins[1:], atCall, wave, carrier, err)
		}
	}()
	for ; len(ins) > 0; ins = ins[1:] {
		if e := ins[0].unref(atCall, wave, carrier); e != nil {
			*err = errors.Join(*err, e)
		}
	}
}

// unrefChainAtCall is unrefAll for the instances of a rider chain that a user's call
// releases.
//
//nolint:gocritic // see unrefAll
func unrefChainAtCall(n *flowRiderNode, carrier *ctxMeta, err *error) {
	defer func() {
		if n != nil {
			unrefChainAtCall(n.next, carrier, err)
		}
	}()
	for ; n != nil; n = n.next {
		if n.inst != nil {
			if e := n.inst.unref(true, nil, carrier); e != nil {
				*err = errors.Join(*err, e)
			}
		}
	}
}

// runFire runs fn once under bodyCtx (which carries the fire chain — see
// buildFireChain — so fn's dispatches hold its instances), delivers fn's error (returned when
// onErr is nil, else handed to onErr while bodyCtx is still live), then releases
// bodyCtx and finally this instance's holds on the enclosing instances (which may
// cascade to fire an outer). The holds release AFTER releaseBodyContext (defer
// ordering), so each outer's count is covered until this fire is fully done — no
// outer fires early regardless of unref order. atCall/wave describe how a cascaded
// outer fires (see unref); an error it returns joins here (own error first). A panic in fn
// propagates, like every user body.
func (in *flowInstance) runFire(
	bodyCtx context.Context, atCall bool, wave *waveImpl, onErr func(context.Context, error),
) (err error) {
	// A cascaded outer fire's last carrier is THIS fire: pin the fire meta, its
	// rider chain nodes, AND the chain's instances across the cascade, which
	// runs after releaseBodyContext has dropped the meta's owner ref and the
	// chain's node/instance refs. Without the node pin, the outer's
	// buildFireChain would walk freed nodes. Without the instance pin, it would
	// re-ref instances below the outer's node that may already have fired.
	fireMeta, _ := metaFromContext(bodyCtx)
	fireRiders := fireMeta.riders
	refMeta(fireMeta)
	nodeRef(fireRiders)
	flowRefRiders(fireRiders)
	// Deferred first → runs last: release the enclosing holds only after
	// releaseBodyContext.
	//nolint:contextcheck // a cascaded async fire roots at the scheduler ctx by design
	defer func() {
		// A release here that ends a flow fires it as this fire's continuation.
		// The chain release of a fire that runs in place cannot end one (its frame runs
		// inside a carrier of every chain instance), so its wave, which can be nil, is
		// never used.
		flowUnrefRiders(fireRiders, wave, fireMeta)
		nodeUnref(fireRiders)
		unrefMeta(fireMeta)
	}()
	//nolint:contextcheck // as above
	defer func() {
		holds := in.holds
		in.holds = nil
		unrefAll(holds, atCall, wave, fireMeta, &err)
	}()
	defer releaseBodyContext(bodyCtx)
	fnErr := in.fn(bodyCtx, in.val)
	if onErr != nil {
		if fnErr != nil {
			onErr(bodyCtx, fnErr) // route to the wave errSink while bodyCtx is still live
		}
	} else {
		err = fnErr
	}
	return err
}

// ─────────────────────────────────────────────────────────────────────────────
// Coalescing (CP-R6b): definitional-tag follow-ups across INDEPENDENT flows.
//
// A definitional follow-up fires once per flow (R6a) — trivially, within a shared
// chain, because every infusion dedups to one instance. But when flows with no
// common ancestor each infuse the same tag, they arrive as SEPARATE instances; left
// alone each fires. The unit of aggregation is a funnel INSTANCE: a flow is defined
// by its data, not its operations, so the set of items one funnel instance
// accumulates IS one aggregated flow, and its definitional follow-up must fire once.
// Independent flows that co-accumulate in the same instance therefore coalesce into
// one lifetime; flows that land in DIFFERENT instances are different flows and fire
// separately (correctly — whether two independent submits meet in one instance is a
// runtime property, since submit runs inline or async, not a merge we force).
//
// Coalescing merges the co-accumulated instances via a serial union-find under the
// tag's mergeMu: the instances are the leaves (an explicit leaf would be 1:1 with
// its instance, so there is none — inst.shared points straight at a merge parent),
// every merge links two roots under a fresh parent, and the follow-up fires once
// when the component root's refs reach zero. The merge happens in instanceFlow.addTag —
// the funnel is the ONLY merge site (skim is a continuation, a nested subwave shares
// an ancestor — docs/decisions/flow-rider-chain.md); the day another op introduces a
// fan-in, mergeDefinitional's "only merge site" assumption reopens.
// ─────────────────────────────────────────────────────────────────────────────

// sharedNode is a node in the coalescing union-find hierarchy. refs counts the
// live things pointing here: definitional instances whose shared field references
// this node, plus child nodes whose parent references it. Every field is
// read/written only under the owning tag's mergeMu (reached via a member
// instance's id), so refs is a plain int, not an atomic.
type sharedNode struct {
	parent *sharedNode
	refs   int
	// holds accumulates the enclosing-instance holds of every merged branch,
	// migrated up the tree as branches complete (derefShared) and released once at
	// the component fire, so each branch's outer follow-ups unblock — inner-holds-
	// outer carried across the fan-in.
	holds []*flowInstance
}

// sharedNodePool recycles shared nodes; freeSharedNode returns them as components
// dissolve. flowSharedAllocHook is the test conservation seam.
var sharedNodePool = omnipool.For[sharedNode]()

// Reset is the omnipool recycle hook: drop the slice backing promptly and zero the
// node for reuse.
func (s *sharedNode) Reset() {
	s.parent = nil
	s.refs = 0
	s.holds = nil
}

var flowSharedAllocHook atomic.Pointer[func(int)]

func flowSharedAlloc(delta int) {
	if h := flowSharedAllocHook.Load(); h != nil {
		(*h)(delta)
	}
}

func newSharedNode() *sharedNode {
	s := sharedNodePool.Get()
	flowSharedAlloc(1)
	return s
}

func freeSharedNode(s *sharedNode) {
	flowSharedAlloc(-1)
	sharedNodePool.Release(s)
}

// findRoot walks parent pointers to the component root (no path compression — a
// deref is O(component depth) and merges are rare). Caller holds the tag's mergeMu.
func findRoot(s *sharedNode) *sharedNode {
	for s.parent != nil {
		s = s.parent
	}
	return s
}

// mergeDefinitional coalesces two live definitional instances of the same tag into
// one component. Caller holds a.id.mergeMu (== b.id.mergeMu; same tag). Both
// operands are provably LIVE — the accumulate item and the funnel each hold a ref,
// so count>0 and neither can be reaching count→0 concurrently (ref-before-release,
// so there is no merge-vs-death race). Idempotent: already-shared roots are a
// no-op, which is the common case (a funnel re-meets the same instances every
// item). refs invariant: a node counts its direct instances plus its child nodes.
func mergeDefinitional(a, b *flowInstance) {
	switch {
	case a.shared == nil && b.shared == nil:
		p := newSharedNode()
		p.refs = 2 // a and b both anchor here
		a.shared = p
		b.shared = p
	case a.shared == nil:
		r := findRoot(b.shared)
		r.refs++ // a joins the component as a direct instance
		a.shared = r
	case b.shared == nil:
		r := findRoot(a.shared)
		r.refs++
		b.shared = r
	default:
		ra := findRoot(a.shared)
		rb := findRoot(b.shared)
		if ra == rb {
			return // already one component
		}
		p := newSharedNode()
		p.refs = 2 // ra and rb become its children
		ra.parent = p
		rb.parent = p
	}
}

// derefShared drops one ref on s and cascades: a node reaching zero migrates its
// accumulated holds up to its parent and is freed, then the parent is dereffed. It
// returns (root, true) when the cascade reaches a root (no parent) at zero — the
// whole aggregated flow is done, and the caller fires once and frees root — or
// (nil, false) when a node stops above zero (the component is still live). Caller
// holds the tag's mergeMu.
func derefShared(s *sharedNode) (*sharedNode, bool) {
	for {
		s.refs--
		if s.refs > 0 {
			return nil, false
		}
		if s.refs < 0 {
			panic("streampool: shared coalesce node refs underflow")
		}
		if s.parent == nil {
			return s, true // component root reached zero → fire once
		}
		p := s.parent
		p.holds = append(p.holds, s.holds...)
		s.holds = nil
		freeSharedNode(s)
		s = p
	}
}

// coalesceAtZero runs at a definitional instance's count→0, under its tag's
// mergeMu. It decides whether THIS instance runs the follow-up's single fire:
//
//   - never merged (shared == nil, the common case) → true: fire directly, on its
//     own holds and enclosing, exactly as a non-coalesced definitional instance;
//   - merged, but the component is still live after this branch's deref → false:
//     the branch has stepped aside — its holds are migrated into the tree (released
//     later at the component fire), its enclosing chain released, and it is
//     recycled here; the caller just returns;
//   - merged, and this branch closed the component → true: it adopts the whole
//     component's accumulated holds onto in.holds and fires once (under its own
//     enclosing — a fan-in has no single canonical context; the last-standing
//     branch, typically the downstream output flow, is the principled "true end").
//
// The fire itself runs in the caller AFTER mergeMu is released — user code never
// runs under the lock.
func (in *flowInstance) coalesceAtZero() (fire bool) {
	mu := &in.id.mergeMu
	mu.Lock()
	if in.shared == nil {
		mu.Unlock()
		return true
	}
	s := in.shared
	s.holds = append(s.holds, in.holds...)
	in.holds = nil
	root, done := derefShared(s)
	if !done {
		mu.Unlock()
		nodeUnref(in.enclosing) // this branch will not fire; drop its enclosing chain
		flowInstancePool.Release(in)
		return false
	}
	in.holds = root.holds // every branch's holds, released by this single fire
	root.holds = nil
	freeSharedNode(root)
	mu.Unlock()
	return true
}

// flowRefRiders / flowUnrefRiders take and release one carrier reference on
// every follow-up instance in a rider chain (each instance appears on at most one
// node per chain, so this is one ref per instance) — the instance-firing count,
// distinct from the node-pooling refs a carrier takes via nodeRef/nodeUnref at the
// same sites. Paired by construction: borrowBodyContext and fire ref;
// releaseBodyContext unrefs. Derived metas (ensureCtxMeta) inherit chains WITHOUT
// either ref (synchronous extents covered by their enclosing carrier); a flush's
// context takes over both refs from the funnel instance (instanceFlow.take) and
// releases them at flush end via releaseBodyContext.
func flowRefRiders(r *flowRiderNode) {
	for n := r; n != nil; n = n.next {
		if n.inst != nil {
			n.inst.ref()
		}
	}
}

// flowUnrefRiders releases the carrier refs of r against wave — the wave of the
// context being released (releaseBodyContext reads it from the meta before
// teardown). A release that ends an instance's flow dispatches a wave-rooted
// fire; the unref return is always nil on this async path (the fire routes its own
// error to wave's errSink). carrier is the meta being released — the last
// carrier whose continuation a fire dispatched here runs as; callers pass it
// while its owner ref is still held, never nil.
func flowUnrefRiders(r *flowRiderNode, wave *waveImpl, carrier *ctxMeta) {
	for n := r; n != nil; n = n.next {
		if n.inst != nil {
			_ = n.inst.unref(false, wave, carrier)
		}
	}
}

// flowErrSink is the framework-owned, wave-agnostic error sink for follow-up
// firings (the funnelErrSink shape): its handler returns the error as-is so it
// surfaces via the target wave's drain. A single package-level sink serves
// every follow-up on every wave — the firing supplies the target wave.
var flowErrSink = newInternalSkimmer[struct{}](NewErrHandler(func(_ context.Context, err error) error {
	return err
}))

// flowFireWork carries a wave-rooted follow-up firing to the executor (the
// funnelInstance pattern): the fire runs user code, so it gets a pool worker and
// never runs inside completion/release machinery. It embeds a bare workq.WorkItem
// (not poolWork) — the wave is kept alive by the IncrementReference the dispatch
// took, dropped in Run — and rides borrowSrcCtx, the stable scheduler ctx stashed
// by Execute, so the fire body ctx roots at the wave/scheduler, not a recycled
// per-item ctx.
type flowFireWork struct {
	workq.WorkItem
	inst         *flowInstance
	wave         *waveImpl
	borrowSrcCtx context.Context //nolint:containedctx // borrow source for the fire body ctx
	// borrowSrcMeta is the meta on borrowSrcCtx, resolved and ref-pinned in
	// Execute (the synchronous safe point) for Run to borrow from, never
	// re-read from the stashed ctx (docs/decisions/ctxmeta-parent-refcount.md).
	borrowSrcMeta *ctxMeta
	// carrierMeta is the LAST CARRIER — the meta whose release dropped the
	// final carrier ref — pinned at the count→0 dispatch (refMeta; see unref).
	// The fire runs as its continuation: same tree position, riders =
	// fireRiders, the chain buildFireChain assembled at the dispatch (the
	// carrier chain minus the fired binding, refs pre-taken —
	// driver-contexts.md, "Fire").
	carrierMeta *ctxMeta
	fireRiders  *flowRiderNode
}

// Execute is the scheduler side: stash the borrow source for Run — ctx plus its
// meta, pinned here at the synchronous safe point (before the publishing
// handoff, mirroring funnelInstance.Execute) — then hand the fire to the
// executor: block-as-demand on the inline top-level dispatch only, else onto
// the executor's backlog. A path that does not hand off drops the pin; the
// retry re-pins.
func (wk *flowFireWork) Execute(ctx context.Context, ex workq.Execution) error {
	srcMeta, _ := metaFromContext(ctx)
	refMeta(srcMeta)
	wk.borrowSrcCtx = ctx
	wk.borrowSrcMeta = srcMeta
	if !ex.MayBlock() {
		bodyExecutor.Accept(wk)
		ex.Starting()
		return nil
	}
	err := bodyExecutor.PushBack(waitCanceler(ctx), wk)
	if err == nil {
		ex.Starting()
	} else {
		unrefMeta(srcMeta)
	}
	return err
}

// Run is the execpool.Task entry: recycle the shell first, then run the fire on
// this executor worker under a wave-rooted body ctx, routing fn's error to the
// wave's errSink, and finally drop the keep-alive reference the dispatch took.
//
//nolint:contextcheck // src is the borrow source for the fire body ctx, not a propagated arg
func (wk *flowFireWork) Run(ee *workerExEnv) {
	inst := wk.inst
	wave := wk.wave
	src := wk.borrowSrcCtx
	srcMeta := wk.borrowSrcMeta
	carrier := wk.carrierMeta
	fireRiders := wk.fireRiders
	wk.inst = nil
	wk.wave = nil
	wk.borrowSrcCtx = nil
	wk.borrowSrcMeta = nil
	wk.carrierMeta = nil
	wk.fireRiders = nil
	flowFireWorkPool.Release(wk)

	// The fire body ctx is the LAST CARRIER's continuation
	// (driver-contexts.md, "Fire"): the carrier's tree position (same parent),
	// riders = fireRiders (the carrier's chain minus the fired binding, built
	// and ref'd at the dispatch) — so the fire sees riders the carrier
	// acquired after registration. Its ctx ANCESTRY stays rooted at the stable
	// scheduler ctx (src) in every arm: a fire is end-of-flow work with its
	// own error routing, deliberately SHIELDED from a long-gone submitter's
	// cancellation (the resolution of the design record's open point —
	// cleanup semantics: a fire, e.g. an otel span end, must run even when
	// the request that spawned the flow was canceled).
	var bodyCtx context.Context
	var m *ctxMeta
	switch {
	case carrier.wave == wave && carrier.RefExclusive():
		// Sole holder is our dispatch pin: the carrier's owner release has
		// completed and no async children survive — custody has RETURNED, so
		// ADOPTING and mutating in place satisfies the immutability invariant
		// rather than excepting it. Position fields (parent + its ref,
		// parentWaves, wave) stay; execution fields are re-stamped for the
		// fire extent: worker ee (exEnv is NEVER carried across extents), no
		// held handle (the carrier's was released with its body), permitRoot
		// (the fire runs on a fungible worker), skim ctxType (fires are
		// skim-class for the nesting vet), none of the marks that say what
		// kind of body the carrier was, and a fresh account anchor (the
		// carrier's exit Closed it; the Reset releases its settled stash —
		// sole custody, no reader can remain). The selfCtx is re-homed onto
		// the scheduler ctx for the shielded ancestry above (sole custody:
		// nothing can still resolve the old child). Our dispatch pin becomes
		// the meta's owner ref, dropped by runFire's releaseBodyContext.
		m = carrier
		if m.hasOwnRiders {
			nodeUnref(m.riders)
			m.hasOwnRiders = false
		}
		m.riders = fireRiders // refs arrived with the chain
		m.setReads(nil, false)
		m.held = nil
		m.reg = nil
		m.pumpHandler = false
		m.accum.reset()
		m.upward = false
		m.permitRoot = true
		m.ctxType = skimContext
		m.accounts.Reset()
		m.cancelNode.Leave() // the new ctx has another Done channel
		metaCtxPool.Free(m.selfCtx)
		bodyCtx = metaCtxPool.WithValue(src, m)
		m.selfCtx = bodyCtx
	default:
		// Other holders remain (async children of the carrier are still
		// running), or the carrier has no wave (a pin): COPY-ON-WRITE sibling — a fresh pooled meta at the SAME
		// tree position (carrier's parent, ref'd by the borrow), the fire
		// chain's refs adopted, a fresh execution stamp, never the carrier's
		// exEnv.
		bodyCtx, m = newBorrowedMeta(src, carrier.parent, wave, skimContext)
		m.riders = fireRiders // refs arrived with the chain
		unrefMeta(carrier)    // drop the dispatch pin; the sibling holds its own parent ref
	}
	m.executionEnvironment = ee
	inst.mark(m)
	unrefMeta(srcMeta) // the borrow holds its own parent ref now; drop the Execute pin

	defer func() {
		inst.fired()
		wave.state.DecrementReference()
		wavePool.Release(wave) // drop the paired object-lifetime reference (may recycle the impl)
	}()
	// runFire returns nil here (onErr routes the error); the async fire owns it.
	_ = inst.runFire(bodyCtx, false, wave, routeFollowUpErr(wave))
}

// Free is a no-op: the controller calls it right after Execute's successful
// handoff, possibly concurrently with Run, so it must not touch the shell
// (the funnelInstance precedent).
func (wk *flowFireWork) Free() {}

var flowFireWorkPool = omnipool.For[flowFireWork]()
