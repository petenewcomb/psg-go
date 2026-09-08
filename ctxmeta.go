// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/petenewcomb/streampool/internal/ctxpool"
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
	// parentWaves is the cross-wave ancestry set (see [parentWaveSet]): a refcounted,
	// pooled, WeakRef-keyed set shared by pointer along the dispatch chain,
	// used only to reject upward dispatch/skim. nil when the body has no cross-wave
	// ancestry. A reference is held from assignment until this meta's Reset.
	parentWaves *parentWaveSet
	ctxType     contextType
	// riders is the head of the flow rider chain in scope
	// (docs/decisions/flow-rider-chain.md): a linked chain of one-binding nodes
	// shared by pointer along the causal dispatch chain, walked on read. nil when
	// no enclosing WithFlow registered anything. Inherited verbatim by derived metas
	// (ensureCtxMeta) and by body borrows from the dispatch-time ctx
	// (borrowBodyContext); severed to the tag union at the funnel accumulate→flush
	// fan-in (funnelInstance.flush via flowFanInContext).
	riders *flowRiderNode
	executionEnvironment

	// Recycling bookkeeping. selfCtx is the ctxpool child carrying this meta —
	// every creation path sets it, and unrefMeta frees it when refs drains, so
	// a child ctx is never re-stamped while anything can still resolve this
	// meta through it. ownsExEnv is true when THIS meta allocated its
	// topLevelExEnv (a derived skim meta reuses its parent's, so it must not
	// double-free it).
	selfCtx   context.Context //nolint:containedctx // the ctxpool child this meta rides; freed at refs==0
	ownsExEnv bool

	// origin is the flush body's origin link (docs/decisions/
	// context-pinning-and-origin-access.md): the last accumulate's meta,
	// stamped from the funnel instance's rolling driver pin while that pin is
	// still held — the ONE origin that is not the meta's own parent (a flush
	// body's parent is the scheduler-side borrow source, framework plumbing).
	// Set under single-party custody (the flush's own borrow or fan-in clone,
	// before the user body runs), cleared by releaseBodyContext; atomic so a
	// composed OriginFlow walk racing the clear reads a coherent pointer. nil
	// on every non-flush meta.
	origin atomic.Pointer[ctxMeta]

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
// ref), and it must NOT drop the parent ref: that ref (this meta's hold on its parent) is
// unwound ITERATIVELY by unrefMeta's loop, not here, so the cascade never recurses through
// Release.
func (cm *ctxMeta) Reset() {
	if cm.ownsExEnv {
		if ee, ok := cm.executionEnvironment.(*topLevelExEnv); ok {
			topLevelExEnvPool.Release(ee)
		}
	}
	if cm.selfCtx != nil {
		ctxpool.Free(cm.selfCtx)
	}
	releaseParentWaveSet(cm.parentWaves)
	cm.accounts.Reset()
	cm.wave = nil
	cm.parent = nil
	cm.held = nil
	cm.parentWaves = nil
	cm.ctxType = topLevelContext
	cm.riders = nil
	cm.executionEnvironment = nil
	cm.selfCtx = nil
	cm.ownsExEnv = false
	cm.permitRoot = false
	cm.origin.Store(nil)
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
		parent := m.parent
		if !bodyMetaPool.Release(m) {
			return
		}
		m = parent
	}
}

// syncParent returns parent when it belongs to the same synchronous extent,
// and nil at an async boundary (a permitRoot meta runs on a fungible worker
// goroutine; what lies above it is its dispatcher's stack, not this one's).
func (cm *ctxMeta) syncParent() *ctxMeta {
	if cm.permitRoot {
		return nil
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
// already parked, so the park bracket's re-entrancy contract needs no state
// checks here (parkHeldPermits parks only what is claimed).
func (cm *ctxMeta) currentHeldPermit() *heldPermit {
	for m := cm; m != nil; m = m.syncParent() {
		if m.held != nil {
			return m.held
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
	// Only top-level work — the entry point into the wave — blocks for backpressure.
	// A body's in-flight downstream routing (task, skim, or funnel context alike)
	// postpones instead: it is already-admitted work, so blocking it would pin its
	// permit without bounding entry, which the Governor and the top-level block-and-help
	// gate already handle.
	return cm.ctxType == topLevelContext
}

func (cm *ctxMeta) Lock() {
	if cm.IsTopLevel() {
		cm.executionEnvironment.Lock()
	}
}

func (cm *ctxMeta) Unlock() {
	if cm.IsTopLevel() {
		cm.executionEnvironment.Unlock()
	}
}

// wait yields once before a top-level dispatch adds more work, giving existing
// work a chance to run. A single Gosched is the essential part; the rest of the
// backpressure story (governor, block-and-help) bounds entry.
func wait() {
	runtime.Gosched()
}

func (cm *ctxMeta) TryExecuteNow(
	ctx context.Context,
	deadline time.Time,
	work workq.Work[permits.Wake],
) (bool, error) {
	traceRegion := "ctxMeta.TryExecuteNow"
	defer trace.StartRegion(ctx, traceRegion).End()

	driver := inlinePool.Get()
	defer inlinePool.Release(driver)

	if cm.IsTopLevel() {
		// Make sure existing work has a chance to run before we add more.
		wait()

		// Apply backpressure at top level by processing some outstanding work first.
		// Synchronous on the dispatching goroutine, where this meta's naked wave pointer
		// is pinned by the dispatch.
		err := cm.wave.yield(ctx, deadline)
		if err != nil {
			return false, err
		}
		// The wave's gate: a try never parks, so a closed gate is "cannot".
		if admitted, err := cm.wave.workQueue.Admit(ctx, nil); err != nil || !admitted {
			return false, err
		}
	}

	// Deadline interpretation (as currently implemented):
	//   - past time → fail-fast (no attempt)
	//   - other     → attempt once
	// The "attempt once" semantic is Inline.Try's: the driver permits no
	// blocking. Forever and future deadlines do not currently
	// install genuine bounded-wait blocking at this level; that is
	// deferred Thread C work (see WORKING_NOTES). Naively enabling
	// listen capability here causes hangs because the timer/listener
	// plumbing through taskPostWork isn't fully wired (known open
	// issue: "Deadline propagation in taskPostWork").
	if !deadline.IsZero() && !isForever(deadline) && !time.Now().Before(deadline) {
		return false, nil
	}

	return driver.Try(ctx, work)
}

func (cm *ctxMeta) ExecuteNowOrQueue(
	ctx context.Context,
	work workq.Work[permits.Wake],
) error {
	traceRegion := "ctxMeta.ExecuteNowOrQueue"
	defer trace.StartRegion(ctx, traceRegion).End()

	driver := inlinePool.Get()
	defer inlinePool.Release(driver)

	if !cm.ShouldBlock() {
		if queueDriver := cm.Driver(); queueDriver != nil {
			// A nested dispatch inside a driven body (a skim handler): one
			// registration-free inline try, and a miss lands on the driving
			// controller's postponed queue — retried, and its demand attended,
			// by the driver's next pass before any new work starts.
			started, err := driver.Try(ctx, work)
			if err != nil || started {
				if !started {
					work.Free()
				}
				return err
			}
			queueDriver.Queue(work)
			return nil
		}
		// Not under a driving controller: the execution environment routes to
		// its own intake (a worker's environment posts to the scheduler).
		return cm.Dispatch(ctx, driver, work)
	}

	// Top-level: the dispatch blocks to started-or-error.
	// Park bracket: the WHOLE blocking dispatch — the
	// backpressure yield, any governor/limiter block-and-help
	// waits, and the inner post — is one park for an enclosing
	// body's held units (a subwave dispatch runs on the body's
	// goroutine): the body parks, so it holds nothing, and
	// returns through the claimant tier when the dispatch
	// resolves. The return must come after the inner post: on
	// self-acquisition (the dispatched op shares the holder's
	// limiter), returning any earlier waits on a task that
	// hasn't been queued yet. Interior brackets (Wave.block,
	// blockAndHelp) no-op while the set stays parked — the
	// return belongs to this bracket.
	if cm.wave != nil {
		if h := parkHeldPermits(cm); h != nil {
			defer h.returnHeldPermits(ctx)
		}
	}

	// Make sure existing work has a chance to run before we add more.
	wait()

	// Apply backpressure at top level by processing some outstanding work first
	err := cm.wave.yield(ctx, time.Time{})
	if err != nil {
		work.Free()
		return err
	}
	// The wave's gate: while the backlog is at the threshold, park in
	// block-and-help and skim it down before adding more.
	if _, err := cm.wave.workQueue.Admit(ctx, cm.wave.blockFn); err != nil {
		work.Free()
		return err
	}

	return cm.Dispatch(ctx, driver, work)
}

var inlinePool = omnipool.For[workq.Inline[permits.Wake]]()

type executionEnvironment interface {
	Lock()
	Unlock()

	Group() workq.GroupID
	PushGroup(workq.GroupID)
	PopGroup()

	// Driver is the controller driving the innermost body on this goroutine,
	// nil when none is: a nested dispatch's miss lands on its queue.
	Driver() workq.Execution[permits.Wake]
	PushDriver(workq.Execution[permits.Wake])
	PopDriver()
	// Dispatch carries out a top-level dispatch of work: run it here under
	// the inline driver, or hand it to the scheduler.
	Dispatch(context.Context, *workq.Inline[permits.Wake], workq.Work[permits.Wake]) error
}

type baseExEnv struct {
}

// Release returns the exEnv's pooled resources to their shared pools. Should be
// called via defer when the goroutine that owns this exEnv is exiting.
func (ee *baseExEnv) Release() {
}

type integrationExEnv struct {
	baseExEnv
	groupStack  []workq.GroupID
	driverStack []workq.Execution[permits.Wake]
}

func (ee *integrationExEnv) Group() workq.GroupID {
	if len(ee.groupStack) == 0 {
		return workq.InvalidGroupID
	}
	return ee.groupStack[len(ee.groupStack)-1]
}

func (ee *integrationExEnv) PushGroup(group workq.GroupID) {
	ee.groupStack = append(ee.groupStack, group)
}

func (ee *integrationExEnv) PopGroup() {
	if len(ee.groupStack) == 0 {
		panic("group stack underflow")
	}
	ee.groupStack = ee.groupStack[:len(ee.groupStack)-1]
}

func (ee *integrationExEnv) Driver() workq.Execution[permits.Wake] {
	if len(ee.driverStack) == 0 {
		return nil
	}
	return ee.driverStack[len(ee.driverStack)-1]
}

func (ee *integrationExEnv) PushDriver(driver workq.Execution[permits.Wake]) {
	if driver == nil {
		panic("driver must not be nil")
	}
	ee.driverStack = append(ee.driverStack, driver)
}

func (ee *integrationExEnv) PopDriver() {
	if len(ee.driverStack) == 0 {
		panic("driver stack underflow")
	}
	ee.driverStack = ee.driverStack[:len(ee.driverStack)-1]
}

type topLevelExEnv struct {
	integrationExEnv
	mu sync.Mutex
}

// topLevelExEnvPool recycles the per-top-level-dispatch execution environments,
// keeping the steady top-level Submit path allocation-free. Get/Put are paired
// by topLevelCtxMeta (owned) and releaseTopLevelContext.
var topLevelExEnvPool = omnipool.For[topLevelExEnv]()

// Reset implements omnipool.Resetter. It clears the reusable fields but deliberately
// does NOT touch mu: omnipool's default (zeroing via *ee = *new(T)) would copy the
// mutex, so a Reset that leaves the (released-while-unlocked) mutex in place keeps
// the type pool-safe and preserves the group/queue stack capacity.
func (ee *topLevelExEnv) Reset() {
	ee.groupStack = ee.groupStack[:0]
	ee.driverStack = ee.driverStack[:0]
}

func (ee *topLevelExEnv) Lock() {
	ee.mu.Lock()
}

func (ee *topLevelExEnv) Unlock() {
	ee.mu.Unlock()
}

// Dispatch runs a top-level dispatch here, on the dispatching goroutine,
// under the inline driver: it blocks to started-or-error.
func (ee *topLevelExEnv) Dispatch(
	ctx context.Context, driver *workq.Inline[permits.Wake], work workq.Work[permits.Wake],
) error {
	return driver.Run(ctx, work)
}

// metaFromContext returns the ctxMeta stamped on ctx (and whether one was found). It
// is the single READ seam for the meta-on-context lookup: every meta is carried as a
// ctxpool child's value (body borrows and the derivations in ensureCtxMeta alike), so
// the lookup is a single ctxpool.GetValue — the nearest child wins.
func metaFromContext(ctx context.Context) (*ctxMeta, bool) {
	return ctxpool.GetValue[*ctxMeta](ctx)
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
		// Gen-guarded ancestry test: a stale ancestor handle (recycled-and-reused impl)
		// must not false-match this live wave.
		if meta.parentWaves.has(omnipool.NewWeakRef(wv)) {
			panic("Context belongs to a child wave")
		}
		panic("Context belongs to a different wave")
	}

	trace.Logf(ctx, traceRegion, "ctxMeta=%v", meta)

	return ctx, meta
}

func (wv *waveImpl) ensureCtxMeta(
	ctx context.Context,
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
	var parentWaves *parentWaveSet
	var exEnv executionEnvironment
	if sourceMeta != nil {
		switch sourceMeta.wave {
		case wv:
			parentWaves = retainParentWaveSet(sourceMeta.parentWaves)
			ctxType = sourceMeta.ctxType
			exEnv = sourceMeta.executionEnvironment
		case nil:
			// A wave-less meta (a top-level WithFlow scope): nothing to join
			// wave-wise — inherit its (nil) ancestry and derive as top-level.
			parentWaves = retainParentWaveSet(sourceMeta.parentWaves)
		default:
			// Cross-wave: gen-guarded ancestry test, then join the source's own wave
			// into a fresh derived set (derivedParentWaveSet builds it).
			if sourceMeta.parentWaves.has(omnipool.NewWeakRef(wv)) {
				panic("Context belongs to a child wave")
			}
			parentWaves = derivedParentWaveSet(sourceMeta.parentWaves, sourceMeta.wave, wv)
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
	meta.parentWaves = parentWaves
	meta.ctxType = ctxType
	meta.executionEnvironment = exEnv
	if sourceMeta != nil {
		meta.riders = sourceMeta.riders // flow riders inherit verbatim along derivations
	}

	// Stamp the derived meta onto a ctxpool child of ctx. The child descends from
	// the submit/drive ctx, so cancellation rides that ancestry — the Wave owns no
	// ctx.
	ctx = ctxpool.WithValue(ctx, meta)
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
	ctx context.Context, checkCtxType func(ctxType contextType),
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

	ctx, meta := wv.ensureCtxMeta(ctx,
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

	ctx, meta, ownedTop := wv.topLevelCtxMeta(ctx, func(ctxType contextType) {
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
	ctx, skimMeta := wv.ensureCtxMeta(ctx,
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
