// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/petenewcomb/streampool/internal/canceltree"
	"github.com/petenewcomb/streampool/internal/omnipool"
	"github.com/petenewcomb/streampool/internal/permits"
	"github.com/petenewcomb/streampool/internal/trace"

	"github.com/petenewcomb/streampool/internal/workq"
)

type contextType int

//go:generate go run golang.org/x/tools/cmd/stringer@v0.35.0 -type=contextType -linecomment
const (
	topLevelContext contextType = iota // top-level
	taskContext                        // task
	skimContext                        // skim
	funnelContext                      // funnel
)

type ctxMeta struct {
	// wave is the waveImpl this meta belongs to: both the dispatch/ownership identity
	// (validated by Wave.ctxMeta) and the ambient wave a nil-wave op dispatched from this
	// context resolves to (resolveWave). It is a NAKED pointer, not a gen-guarded handle,
	// because every read of it is provably live: the meta's own wave is read only
	// synchronously on a goroutine whose dispatch/body pins it, or via a syncParent walk
	// (bounded by permitRoot) that only ever touches stack-pinned ancestors. A meta can
	// outlive its wave via the refcounted .parent link, but nothing reads .wave across
	// that link (the wave-bearing walks all use syncParent). nil on a meta not derived
	// through a Wave. (The genuinely cross-lifetime holder is parentWaves below, which
	// therefore IS gen-guarded.)
	wave *waveImpl
	// parent links to the ctxMeta this one was derived or borrowed from — the
	// context it descends from along the value chain, for sync derivations
	// (top-level→skim, body→subwave) AND async borrows (borrowBodyContext).
	// The link is refcounted (refs): a child holds its parent alive until the
	// child itself releases, so a borrowed-from context outlives every body
	// borrowed from it even when the borrower runs async
	// (docs/decisions/ctxmeta-parent-refcount.md). The chain is therefore
	// walkable across async boundaries; walks that must stay within one
	// synchronous extent (permit inheritance, the skim-nesting vet, the flow
	// fan-in boundary, permit-forest construction) step via syncParent, which
	// stops at a permitRoot: the
	// pool's base ctx may carry a foreign wave's meta, and inheriting e.g. a
	// permit link there would let a worker find its dispatcher's permit across
	// the goroutine boundary. See docs/limiter-suspend-resume.md,
	// "Serialization and scoping".
	parent *ctxMeta
	// StrongRefCounter counts the holders of this meta (embedded, promoting AddRef/RefCount): its
	// owner (the dispatch or work item that created it, dropped via releaseBodyContext /
	// releaseTopLevelContext), each live child meta (taken at derivation or borrow via
	// refMeta, dropped when the child's own release cascades in unrefMeta), and transient
	// pins across scheduler stash windows (funnelInstance / flowFireWork Execute→Run). The
	// meta — and the selfCtx ctxpool child that carries it — recycles only at zero (newCtxMeta
	// arms the owner ref via the pool's Get); that is what keeps a stashed borrow source valid
	// until its async reader is done. a64 (no generation): every holder is strong.
	omnipool.StrongRefCounter
	// permitRoot marks a meta whose body runs on a fungible worker goroutine
	// (a borrowBodyContext borrow or a follow-up fire): syncParent — and so
	// every synchronous-extent walk — stops here.
	permitRoot bool
	// fire marks a follow-up fire's body meta, async or inline. OriginFlow
	// reports no origin for it: the fire is the last carrier's continuation.
	// An inline fire inside a body is not a permit root, so the mark is
	// explicit (PN 2026-11-30).
	fire bool
	// followUp is set in a follow-up, and in the WithFlow scopes in it. home is then the
	// default wave of the pool where the follow-up was registered, or empty if that was
	// outside any pool. It decides what ops can submit to (resolveFromFollowUp).
	followUp bool
	home     Wave
	// reg is the Regulator of the op whose body runs under this meta: a
	// task, accumulate, flush or skim handler. nil on every other meta,
	// fires included. A body that blocks on a submit teaches it the
	// bottleneck it blocked at (regulatorOf).
	reg *Regulator
	// pumpHandler marks a skim handler's per-item meta: the goroutine under
	// it is a pump inside a handler, which may not wait at a Regulator gate
	// (inPumpHandler; its submits rest there as items instead).
	pumpHandler bool
	// stack is set while the body runs a funnel's value from its list: the meta of the
	// submit on whose stack that is (nil on an executor). The value's own context is
	// that of its submit, but what the goroutine holds and may wait for is in stack.
	stack *ctxMeta
	// accum says that the body is an accumulate or a flush.
	accum accumulating
	// bracket is the park bracket of the pump whose meta this is, or nil for a
	// pump that does not wait. A handler takes the body's units back through it.
	bracket *lazyPark
	// skims counts the body's skim values that wait for a pump.
	skims bodySkims
	// upward marks a dispatch meta derived into a wave of an ancestor pool
	// (an upward submit): its party is the submitter, its parent (see
	// party).
	upward bool
	// held is the native limiter handle (heldPermit) stamped at body entry and
	// found via currentHeldPermit at framework parking points. A stamped handle
	// holds its units in-use while the body runs its own code and releases
	// them across framework parks (a parked body holds nothing,
	// docs/plan/pot-at-park.md). nil for an unlimited op.
	held *heldPermit
	// accounts anchors the body's permit-forest accounts: at most one per
	// pool, installed lazily at first structural need — the body's own or a
	// descendant's — and taken for settlement by the exit's Close
	// (docs/plan/forest-severability.md). Zero when no need ever arises.
	accounts permits.AccountList
	ctxType  contextType
	// riders is the head of the flow rider chain (docs/decisions/flow-rider-chain.md):
	// a linked chain of one-binding nodes shared by pointer along the causal dispatch
	// chain. It is what work dispatched from here carries, and what reads see unless
	// split is set. nil when no enclosing WithFlow registered anything. Inherited
	// verbatim by derived metas (ensureCtxMeta) and by body borrows from the
	// dispatch-time ctx (borrowBodyContext).
	riders *flowRiderNode
	// reads is what reads see if split is set, as it is within an accumulate: that
	// shows the flow of its own item, and what it submits carries that of the instance.
	// The meta has a reference on the chain, and none on its follow-ups. Both are set
	// before user code sees the meta and stay until Reset, as the flow of an origin is
	// read later.
	reads *flowRiderNode
	split bool
	// hasOwnRiders is set if the meta has a reference on riders (see ownRiders).
	hasOwnRiders bool
	executionEnvironment

	// Recycling bookkeeping. selfCtx is the ctxpool child carrying this meta —
	// every creation path sets it, and unrefMeta frees it when refs drains, so
	// a child ctx is never re-stamped while anything can still resolve this
	// meta through it. ownsExEnv is true when THIS meta allocated its
	// topLevelExEnv (a derived skim meta reuses its parent's, so it must not
	// double-free it).
	selfCtx   context.Context //nolint:containedctx // the ctxpool child this meta rides; freed at refs==0
	ownsExEnv bool

	// cancelNode is where goroutines that wait under this meta wait for its
	// cancellation (see waitCanceler).
	cancelNode canceltree.Node

	// poolMeta is set if the ctx descends from its pool's ctx and not from
	// parent's: the pool's scope meta. This meta holds a reference on it, as on
	// parent, because it can outlive the pool.
	poolMeta *ctxMeta

	// pin marks a meta minted by PinFlow (docs/decisions/
	// context-pinning-and-origin-access.md): pinNone for every ordinary meta,
	// pinLive from mint until UnpinFlow, pinExpired after. The live→expired
	// flip is a CAS so a racing double-unpin loses loudly; expired is what the
	// cold entry paths (PinFlow, UnpinFlow, ensureCtxMeta, WithFlow) panic on
	// — best-effort use-after-unpin detection, impossible once the ctxpool
	// child is reused (the documented residual).
	pin atomic.Int32
}

const (
	pinNone int32 = iota
	pinLive
	pinExpired
)

// vetNotExpiredPin panics on a context whose pin has been released: past the
// pin window a framework ctx is invalid, the same rule as every extent.
func (cm *ctxMeta) vetNotExpiredPin() {
	if cm.pin.Load() == pinExpired {
		panic("streampool: use of an unpinned flow context (UnpinFlow already called)")
	}
}

// Reset implements omnipool.Resetter: make the meta ready to reuse. It releases the meta's
// OWNED resources — the topLevelExEnv it owns, its selfCtx ctxpool child, its parentWaveSet
// reference, and its settled accounts' refs — and clears every field. It must NOT touch the
// embedded RefCounter (a64: release() left refs at 0; the next pool Get re-arms the owner
// ref), and it must NOT drop the parent and poolMeta refs: those are
// unwound ITERATIVELY by unrefMeta's loop, not here, so the cascade never recurses through
// Release.
func (cm *ctxMeta) Reset() {
	if cm.ownsExEnv {
		if ee, ok := cm.executionEnvironment.(*topLevelExEnv); ok {
			topLevelExEnvPool.Release(ee)
		}
	}
	cm.cancelNode.Leave()
	if cm.selfCtx != nil {
		metaCtxPool.Free(cm.selfCtx)
	}
	cm.accounts.Reset()
	cm.wave = nil
	cm.parent = nil
	cm.held = nil
	cm.ctxType = topLevelContext
	if cm.hasOwnRiders {
		nodeUnref(cm.riders)
		cm.hasOwnRiders = false
	}
	cm.riders = nil
	cm.setReads(nil, false)
	cm.executionEnvironment = nil
	cm.selfCtx = nil
	cm.ownsExEnv = false
	cm.permitRoot = false
	cm.fire = false
	cm.followUp, cm.home = false, Wave{}
	cm.reg = nil
	cm.pumpHandler = false
	cm.stack = nil
	cm.accum.reset()
	cm.bracket = nil
	if n := cm.skims.pending.Load(); n != 0 {
		panic(fmt.Sprintf("streampool: body recycled with %d skim values waiting", n))
	}
	cm.upward = false
	cm.poolMeta = nil
	cm.pin.Store(pinNone)
}

// newCtxMeta draws a meta from the pool with the owner's reference armed (the pool's Get sets
// refs=1), dropped by the owner's release path (releaseBodyContext / releaseTopLevelContext /
// WithFlow's scope exit). Children add their own via refMeta.
func newCtxMeta() *ctxMeta {
	return bodyMetaPool.Get()
}

// newSealedCtxMeta draws a meta for a non-body extent — a scope that can
// never be an admission party (held is stamped only at body entry,
// registration anchors on the body meta, drives lend the driving body's
// permit) — so its anchor is born sealed: account walks skip it, and its
// release owes no settlement. This is the design's never-opened marker
// taken at mint (docs/plan/forest-severability.md §Settlement integration).
func newSealedCtxMeta() *ctxMeta {
	m := newCtxMeta()
	m.accounts.Close()
	return m
}

// refMeta takes one reference on m (nil-safe): a child meta pinning its
// parent, or a transient stash pin (Execute→Run).
func refMeta(m *ctxMeta) {
	if m != nil {
		m.AddRef()
	}
}

// unrefMeta drops one reference on m and, at zero, recycles it — Reset returns its owned
// topLevelExEnv, frees its selfCtx ctxpool child, and releases its parentWaveSet — then drops
// the freed meta's ref on its parent, cascading up. The cascade is ITERATIVE: Release reports
// the recycle, and the loop moves to the parent it copied out BEFORE the call (the recycled
// meta is off-limits — possibly already reused — once Release returns true). A still-owned
// ancestor (a reused ambient meta, or one with other live children) stops the walk above zero
// naturally, subsuming the old releaseParent owned-chain walk.
func unrefMeta(m *ctxMeta) {
	for m != nil {
		parent, poolMeta := m.parent, m.poolMeta
		if !bodyMetaPool.Release(m) {
			return
		}
		unrefMeta(poolMeta) // nests no deeper than the pools do
		m = parent
	}
}

// syncParent returns parent when it belongs to the same synchronous extent,
// and nil at an async boundary (a permitRoot meta runs on a fungible worker
// goroutine; what lies above it is its dispatcher's stack, not this one's). For
// a value from a funnel's list it returns the meta of the submit that runs it.
func (cm *ctxMeta) syncParent() *ctxMeta {
	if cm.permitRoot {
		return cm.stack
	}
	return cm.parent
}

// currentHeldPermit returns the limiter handle held by the body this context is
// synchronously nested under, walking syncParent links and stopping at the first
// stamped handle. The starting meta's own held is visible even when it is itself
// a permitRoot (a body's handle is stamped on its own borrow meta); the walk just
// never crosses INTO a dispatcher's goroutine. Structurally there is at most one
// per chain (every stamp site is a chain root — see the held field doc); under
// help-execution nesting the first handle found is the enclosing body's,
// inside an open bracket, and a nested bracket on it only counts.
func (cm *ctxMeta) currentHeldPermit() *heldPermit {
	for m := cm; m != nil; m = m.syncParent() {
		if m.held != nil {
			return m.held
		}
	}
	return nil
}

// flow returns the rider chain that reads see.
func (cm *ctxMeta) flow() *flowRiderNode {
	if cm.split {
		return cm.reads
	}
	return cm.riders
}

// ownRiders gives cm a chain of its own in place of its riders. It takes over the
// caller's reference, which goes when cm is recycled. The follow-ups in it are covered as
// those of the riders before it.
func (cm *ctxMeta) ownRiders(riders *flowRiderNode) {
	if cm.hasOwnRiders {
		nodeUnref(cm.riders)
	}
	cm.riders, cm.hasOwnRiders = riders, true
}

// inheritFlow gives cm the flow of src, whose references on riders cover cm.
func (cm *ctxMeta) inheritFlow(src *ctxMeta) {
	cm.riders = src.riders
	nodeRef(src.reads)
	cm.setReads(src.reads, src.split)
}

// setReads sets what reads see. cm takes over a reference on the chain.
func (cm *ctxMeta) setReads(reads *flowRiderNode, split bool) {
	nodeUnref(cm.reads)
	cm.reads, cm.split = reads, split
}

// regulatorOf returns the Regulator of the op whose body cm runs in: the
// nearest meta that carries one on the synchronous chain, or nil for a ctx
// outside any regulated body (top-level code, a fire).
func regulatorOf(cm *ctxMeta) *Regulator {
	for m := cm; m != nil; m = m.syncParent() {
		if m.reg != nil {
			return m.reg
		}
	}
	return nil
}

func (cm *ctxMeta) String() string {
	return fmt.Sprintf("{%v Wave=%p exEnv=%p}", cm.ctxType, cm.wave, cm.executionEnvironment)
}

func (cm *ctxMeta) IsTopLevel() bool {
	return cm.ctxType == topLevelContext
}

func (cm *ctxMeta) ShouldBlock() bool {
	// Only top-level work, the entry point into the wave, helps while it waits. A
	// body (task, skim, or funnel context alike) waits without helping, its permits
	// given back.
	return cm.ctxType == topLevelContext
}

// ExecuteNowOrQueue starts work, waiting as the dispatch needs until deadline,
// or leaves it at the Regulator gate that refused it. It reports whether it did
// either, and frees work otherwise.
func (cm *ctxMeta) ExecuteNowOrQueue(
	ctx context.Context,
	work workq.Work,
	reg *Regulator,
	deadline time.Time,
) (admitted bool, err error) {
	traceRegion := "ctxMeta.ExecuteNowOrQueue"
	defer trace.StartRegion(ctx, traceRegion).End()
	defer func() {
		admitted = err == nil
		if err == errExpired { //nolint:errorlint // a sentinel that is never wrapped
			err = nil
		}
		err = causeOf(ctx, err)
	}()

	if !cm.ShouldBlock() {
		// A nested dispatch — a body's downstream routing of already-admitted
		// work, from a skim handler or a task, accumulate, or flush body:
		// one try on this goroutine, which waits, without helping, for the
		// permits it misses (PN 2026-12-23). Nested skim work comes here
		// only if its gate is closed: else it is accepted onto its wave's
		// queue at the submit.
		driver := registeringPool.Get()
		defer registeringPool.Release(driver)
		if !isForever(deadline) {
			driver.SetDeadline(deadline)
		}
		// The body's park bracket for a permit park: opened
		// lazily at the first wait that really parks, closed after the
		// hand-off.
		var lp *lazyPark
		var bracket workq.Securer
		if cm.wave != nil {
			lp = newLazyPark(cm)
			bracket = lp
		}
		// The op's Regulator gate first: a body waits there, inside the same
		// bracket, before its dispatch may park for a permit (WORKING_NOTES
		// item 6, PN 10-25: the body wait first, then the dispatch).
		if _, rested, err := cm.regulate(ctx, cm.gate(reg, work), work, lp, deadline); err != nil || rested {
			if lp != nil {
				lp.end(ctx)
			}
			if err != nil {
				work.Free()
			}
			return false, err
		}
		var err error
		if bracket != nil {
			_, err = driver.TryParking(ctx, defaultPool.Relay(), work, bracket)
		} else {
			_, err = driver.Try(ctx, defaultPool.Relay(), work)
		}
		if lp != nil {
			lp.end(ctx)
		}
		if err != nil {
			work.Free()
		}
		return false, err
	}

	driver := inlinePool.Get()
	defer inlinePool.Release(driver)
	if !isForever(deadline) {
		driver.SetDeadline(deadline)
	}

	// Top-level: the dispatch blocks to started-or-error.
	// Park bracket: one for the whole blocking dispatch (the gate, any limiter
	// block-and-help waits, and the inner post), for an enclosing body's held
	// units, since a subwave dispatch runs on the body's goroutine.
	var lp *lazyPark
	if cm.wave != nil {
		lp = newLazyPark(cm)
		defer lp.end(ctx)
	}

	// The waits below run handlers, so work must be freed also if one of them
	// panics or calls runtime.Goexit.
	owned := true
	defer func() {
		if owned {
			work.Free()
		}
	}()

	// The top-level waits, until both are open at once: the skim backlog
	// (yield skims it empty) and the op's gate (help while a grounding is
	// saturated, or, from a pump inside a handler, rest the work at the
	// gate). Each wait helps, so the other may close meanwhile; the loop
	// leaves when a pass finds the gate open right after a yield (PN
	// 2026-12-06), or when the gate gave this submit the turn: another yield
	// would run handlers and lose it (fair gate, PN 2026-12-08).
	g := cm.gate(reg, work)
	g.intake = !cm.inPumpHandler() // that one rests, and holds up its pump if it waits
	for {
		if err := cm.wave.yield(ctx, deadline, lp); err != nil {
			return false, err
		}
		if g.member(nil) == nil {
			break
		}
		passed, rested, err := cm.regulate(ctx, g, work, lp, deadline)
		if err != nil {
			return false, err
		}
		if rested {
			owned = false
			return false, nil
		}
		if passed {
			break
		}
	}
	owned = false // Run frees it
	driver.SetParkBracket(lp)
	return false, driver.Run(ctx, work)
}

var (
	inlinePool      = omnipool.For[workq.Inline]()
	registeringPool = omnipool.For[workq.Registering[hint]]()
)

// executionEnvironment marks a meta that a dispatch may run from: a worker's
// environment for a body, or the one a top-level dispatch mints.
type executionEnvironment interface {
	executionEnvironment()
}

type topLevelExEnv struct{}

func (*topLevelExEnv) executionEnvironment() {}

// topLevelExEnvPool recycles the per-top-level-dispatch execution environments,
// keeping the steady top-level Submit path allocation-free. Get/Put are paired
// by topLevelCtxMeta (owned) and releaseTopLevelContext.
var topLevelExEnvPool = omnipool.For[topLevelExEnv]()

// metaFromContext returns the ctxMeta stamped on ctx (and whether one was found). It
// is the single READ seam for the meta-on-context lookup: every meta is carried as a
// ctxpool child's value (body borrows and the derivations in ensureCtxMeta alike), so
// the lookup is a single metaCtxPool.Value — the nearest child wins.
func metaFromContext(ctx context.Context) (*ctxMeta, bool) {
	m := metaCtxPool.Value(ctx)
	return m, m != nil
}

// pinSource takes a reference on the meta that ctx carries, if any, for one submit.
// The caller drops it with unrefMeta. It returns ErrExtentEnded if ctx is used
// after its extent. With the reference, ctx cannot end during the submit.
func pinSource(ctx context.Context) (*ctxMeta, error) {
	m, ended := metaCtxPool.Lookup(ctx)
	if ended {
		return nil, ErrExtentEnded
	}
	if m == nil {
		return nil, nil
	}
	if !m.TryAddRef() {
		return nil, ErrExtentEnded
	}
	if now, _ := metaCtxPool.Lookup(ctx); now != m {
		unrefMeta(m) // m was recycled for another context
		return nil, ErrExtentEnded
	}
	return m, nil
}

// vetPoolReach is check 2 (WORKING_NOTES (B) DELTA 8, amended PN
// 2026-10-21 and 12-06): a source meta that carries a pool may derive only
// into a wave of that pool or of an ancestor pool, and reports which (an
// upward submit). The walk climbs the scope metas: each pool on the way is
// running inside its outer extent, synchronously, so the metas and the waves
// they name are live; the source's wave is live because the derivation runs
// inside its extent.
//
// inFlight reports that wv is the wave of an outer body or handler on the
// way (an extent of the submitter's ancestry): that work is in flight, so
// wv cannot be at Flushing, and a nested add into it is safe even after
// it closed — the old upward rule (PN 2026-11-30).
func vetPoolReach(src *ctxMeta, wv *waveImpl) (upward, inFlight bool) {
	if src.wave == nil || src.wave.scope == wv.scope {
		return false, false
	}
	for hop := src.wave.scope.meta.parent; hop != nil && hop.wave != nil; hop = hop.wave.scope.meta.parent {
		if hop.wave == wv && hop.ctxType != topLevelContext {
			inFlight = true
		}
		if hop.wave.scope == wv.scope {
			return true, inFlight
		}
	}
	panic("streampool: dispatch into a wave of another pool, not an ancestor of the submitter's")
}

// reaches reports whether vetPoolReach lets cm dispatch into a wave of ps.
func (cm *ctxMeta) reaches(ps *poolScope) bool {
	for hop := cm; hop != nil && hop.wave != nil; hop = hop.wave.scope.meta.parent {
		if hop.wave.scope == ps {
			return true
		}
	}
	return false
}

// defaultWave returns the default wave of the pool that cm is in, or an empty Wave if it
// is in none. For a follow-up that is the pool where it was registered.
func (cm *ctxMeta) defaultWave() Wave {
	switch {
	case cm.followUp:
		return cm.home
	case cm.wave == nil:
		return Wave{}
	}
	return Wave{h: omnipool.NewWeakRef(cm.wave.scope.defaultWave)}
}

// party returns the meta whose pool waits at a gate for a dispatch of cm,
// and that pool: cm's own, except for an upward submit, whose party is the
// submitter (cm's parent, live during the synchronous dispatch) in its own
// pool. An upward submit waits only on what its own pool's parties may wait
// on (pool-local, PN 2026-12-06). An accumulate runs on its submitter's
// goroutine, or on that of a later submit, so a dispatch from it has that
// submit's party if it is in another pool.
func (cm *ctxMeta) party() (*ctxMeta, *poolScope) {
	if cm.upward {
		return cm.parent.party()
	}
	ps := cm.wave.scope
	for m := cm; m != nil && (m.wave == nil || m.wave.scope == ps); m = m.syncParent() {
		if m.upward {
			return m.parent.party()
		}
		if m.stack != nil {
			if p, other := m.stack.party(); other != ps {
				return p, other
			}
			break
		}
	}
	return cm, ps
}

// ctxMeta returns the ctxMeta already stamped on ctx (for wave wv), validating
// ownership. It never creates a meta — callers use it where one must already be
// present (a body or driver ctx). The lookup is the unified read seam
// (metaFromContext, ctxpool-aware); no ctxMetaMap caching, which would alias a reused
// ctxpool body ctx.
func (wv *waveImpl) ctxMeta(ctx context.Context) (context.Context, *ctxMeta) {
	traceRegion := "Wave.ctxMeta"

	meta, ok := metaFromContext(ctx)
	if !ok {
		panic("Context not associated with a wave")
	}
	if meta.wave != wv {
		panic("Context belongs to a different wave")
	}

	trace.Logf(ctx, traceRegion, "ctxMeta=%v", meta)

	return ctx, meta
}

// kind is the dispatching op's context type, or topLevelContext for a
// derivation that never nests (a skim). A derivation into a wave of a pool
// that is neither the source's nor an ancestor of it panics (check 2). An
// upward submit (into an ancestor pool) and a body's dispatch into another
// wave of its own pool take kind and dispatch as nested work: only a pool's
// top level pumps it (PN 2026-12-01, "the top-level distinction is now just
// pump-or-not"; an upward submit is never top-level, 11-30 and 12-06); a
// nested dispatch may not add to a closed wave, whose Flushing -> Done a
// nested add from zero cannot stop (PN 2026-10-22), unless it is the default
// wave of the source's own pool, or the source is a follow-up.
func (wv *waveImpl) ensureCtxMeta(
	ctx context.Context,
	kind contextType,
	updateFn func(context.Context, *ctxMeta) context.Context,
) (context.Context, *ctxMeta) {
	traceRegion := "Wave.ensureCtxMeta"

	// Source/parent meta via the read seam. The derived meta below is stamped onto a
	// fresh ctxpool child so a later metaFromContext resolves IT (nearest child wins).
	sourceMeta, _ := metaFromContext(ctx)
	if sourceMeta != nil {
		sourceMeta.vetNotExpiredPin()
	}

	ctxType := topLevelContext
	var exEnv executionEnvironment
	upward := false
	if sourceMeta != nil {
		switch sourceMeta.wave {
		case wv:
			ctxType = sourceMeta.ctxType
			exEnv = sourceMeta.executionEnvironment
		case nil:
			// A wave-less meta (a pin, a hold, or a WithFlow scope outside
			// any pool): a flow-only ctx, which derives as top-level; the pool
			// is the wave's (check 2 applies only to a ctx that carries a
			// pool, PN 2026-10-21).
		default:
			// An upward submit is nested whatever its source: it never pumps
			// the outer pool (PN 2026-11-30, 12-06).
			var inFlight bool
			upward, inFlight = vetPoolReach(sourceMeta, wv)
			if upward || sourceMeta.ctxType != topLevelContext {
				// The accumulate of an upward submit is still the submitter's.
				upward = upward || sourceMeta.upward && sourceMeta.accum.queue != nil
				// The default wave cannot be done before the source's: each wave of a
				// pool has a reference on it until its own Done.
				// A submit from a follow-up has a reference of its own (resolveFromFollowUp).
				covered := inFlight || sourceMeta.followUp || !upward && wv == wv.scope.defaultWave
				if !covered && wv.state.IsClosed() {
					panic("streampool: a nested dispatch into a closed wave")
				}
				ctxType = kind
			}
		}
	}

	// wave is the owning/ambient wave for the derived meta; it equals wv on every
	// transition (same-wave keeps it, a cross-wave redirect re-roots it on wv and
	// records the source wave in parentWaves above). Drawn with the owner's ref
	// (newSealedCtxMeta); the derivation pins its source, released when this meta's
	// own count drains (unrefMeta cascade).
	meta := newSealedCtxMeta()
	meta.wave = wv
	meta.parent = sourceMeta
	refMeta(sourceMeta)
	meta.ctxType = ctxType
	meta.upward = upward
	meta.executionEnvironment = exEnv
	if sourceMeta != nil {
		meta.inheritFlow(sourceMeta)
		if upward && sourceMeta.wave.scope != wv.scope {
			meta.ownRiders(outward(meta.riders, sourceMeta.wave.scope, wv.scope))
		}
	}

	// Stamp the derived meta onto a ctxpool child of ctx. The child descends from
	// the submit/drive ctx, so cancellation rides that ancestry — the Wave owns no
	// ctx.
	ctx = metaCtxPool.WithValue(ctx, meta)
	// Record the child so unrefMeta can free it at refs==0. ownsExEnv defaults
	// false here and is set by the caller that knows the derivation shape
	// (topLevelCtxMeta's updateFn).
	meta.selfCtx = ctx

	if updateFn != nil {
		ctx = updateFn(ctx, meta)
	}

	trace.Logf(ctx, traceRegion, "ctxMeta=%v", meta)

	return ctx, meta
}

// checkCtxType should panic if the type is not allowed. The bool return reports
// whether topLevelCtxMeta MINTED a fresh meta (true) or reused one already on ctx
// (false). A caller that owns a freshly minted top-level meta — and whose body does
// not descend from the meta-stamped ctx (the Launcher path roots the body at the
// original caller ctx) — passes that ctx to [releaseTopLevelContext] once the
// synchronous dispatch completes, recycling the meta + exEnv + ctxpool child.
func (wv *waveImpl) topLevelCtxMeta(
	ctx context.Context, kind contextType, checkCtxType func(ctxType contextType),
) (context.Context, *ctxMeta, bool) {
	traceRegion := "Wave.topLevelCtxMeta"

	// Reuse a same-wave meta already on ctx — a body's own meta (dispatching from
	// inside a Skim/Accumulate body), or this wave's top-level/skim meta — rather
	// than re-deriving a copy. Keeps the parent chain short and skips a needless
	// borrow. ensureCtxMeta below handles the no-meta (fresh top-level) and
	// cross-wave cases (where a topLevelExEnv must be stamped). A reused meta is owned
	// by its borrower, so the caller must NOT release it.
	if m, ok := metaFromContext(ctx); ok && m.wave == wv && m.executionEnvironment != nil {
		checkCtxType(m.ctxType)
		return ctx, m, false
	}

	ctx, meta := wv.ensureCtxMeta(ctx, kind,
		func(ctx context.Context, meta *ctxMeta) context.Context {
			checkCtxType(meta.ctxType) // Avoid stamping if invalid
			if meta.executionEnvironment == nil {
				exEnv := topLevelExEnvPool.Get()
				meta.executionEnvironment = exEnv
				meta.ownsExEnv = true // this meta allocated it; it frees it on release
				trace.Logf(ctx, traceRegion, "created new topLevelExEnv=%p, ctxMeta=%v", exEnv, meta)
			}
			return ctx
		},
	)
	checkCtxType(meta.ctxType)
	return ctx, meta, true
}

// releaseTopLevelContext drops the dispatch's ownership of a meta that
// [Wave.topLevelCtxMeta] minted (reported owned==true). Recycling is deferred
// to unrefMeta's refcount: when bodies borrowed from the meta-stamped ctx are
// still in flight, the meta (and its ctxpool child, and the owned chain above
// it) survives on their parent refs and recycles when the last one completes —
// so, unlike its pre-refcount form, this is safe to call while async work
// still descends from ctx. The owned bare-ctx-skim chain (skim meta over a
// freshly minted top-level meta) releases through the same cascade: the skim
// meta's parent ref is the top-level meta's sole remaining count (see
// skimCtxMeta's ownership transfer). Mirrors [releaseBodyContext]. Safe to
// call with a ctx carrying no meta (no-op).
func releaseTopLevelContext(ctx context.Context) {
	if m, ok := metaFromContext(ctx); ok {
		unrefMeta(m)
	}
}

// The bool return is the owned signal (see [Wave.topLevelCtxMeta] /
// [releaseTopLevelContext]): true when this call minted the skim meta — and, for a
// bare-ctx skim, the underlying top-level meta too (linked via releaseParent) — so
// the caller releases the whole chain after the skim drive completes; false when an
// ambient skim meta was reused.
func (wv *waveImpl) skimCtxMeta(ctx context.Context) (context.Context, *ctxMeta, bool) {
	traceRegion := "Wave.skimCtxMeta"

	ctx, meta, ownedTop := wv.topLevelCtxMeta(ctx, topLevelContext, func(ctxType contextType) {
		if ctxType != topLevelContext && ctxType != skimContext {
			panic(fmt.Sprintf("Skim called from %v context but allowed only by top-level or skim context", ctxType))
		}
	})
	if meta.ctxType == skimContext {
		// Reused an ambient skim meta (topLevelCtxMeta never mints skim), so ownedTop is
		// false here — nothing to release.
		return ctx, meta, ownedTop
	}

	// ensureCtxMeta mints a fresh ctxpool child for the skim meta, so it has a
	// distinct identity from the top-level meta. The skim meta reuses the
	// top-level meta's exEnv (ownsExEnv stays false).
	ctx, skimMeta := wv.ensureCtxMeta(ctx, topLevelContext,
		func(ctx context.Context, meta *ctxMeta) context.Context {
			if meta.ctxType != topLevelContext {
				panic(fmt.Sprintf("context type %v is not valid for skim, expected top-level context", meta.ctxType))
			}
			if meta.executionEnvironment == nil {
				panic("top-level context missing executionEnvironment; required for skim")
			}
			meta.ctxType = skimContext
			trace.Logf(ctx, traceRegion, "registering new skim context, ctxMeta=%v", meta)
			return ctx
		},
	)
	if ownedTop {
		// The top-level meta was minted by THIS call, so it belongs to the same
		// owned chain: transfer the dispatch's ownership to the skim meta's
		// parent ref (taken in ensureCtxMeta) by dropping the mint ref. The
		// caller's single releaseTopLevelContext then frees both via the
		// unrefMeta cascade. This Release only drops the mint ref: the skim meta's
		// parent ref keeps the top-level alive, so it must not recycle here.
		if bodyMetaPool.Release(skimMeta.parent) {
			panic("streampool: skim-ownership transfer recycled the top-level meta (skim meta's parent ref missing)")
		}
	}

	if skimMeta.ctxType != skimContext {
		panic(fmt.Sprintf("context type %v is not valid for skim, expected skim context", skimMeta.ctxType))
	}
	return ctx, skimMeta, true
}
