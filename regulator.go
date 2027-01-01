// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"

	"github.com/petenewcomb/streampool/internal/omnipool"
	"github.com/petenewcomb/streampool/internal/walklist"
)

// Regulator is a backpressure domain: the ops that share one hold back
// their intake together while a bottleneck downstream of any of them is
// saturated. A regulator senses the bottlenecks its ops' work reaches and
// throttles the submits that feed them, keeping about one unit waiting at
// each; it limits nothing by itself (a [Limiter] is the cap you set).
//
// Every op has one. By default it is the regulator of the op's construction
// site: the call of New* that built it, so ops built at one site share a
// domain and ops built at different sites do not. [RegulatedBy] names one
// explicitly; [RegulatedAtCaller] moves the site to a helper's caller.
//
// A Regulator is long-lived: create one per backpressure domain, not per
// request. Each starts with nothing learned.
type Regulator struct {
	// id names the regulator in traces.
	id uint64

	// pc is what PC returns.
	pc uintptr

	// self is the Regulator. resolveSite reads it rather than the pointer in a [RegulatedBy]:
	// the compiler then sees that the options of a call do not escape, and does not allocate them.
	self *Regulator

	// permitWaiting counts the domain's tasks that wait for
	// a permit: from the first limiter that comes up short until every
	// limiter covers the op, or it is freed; and again while its claim waits
	// because a reservation was lent before the body started. It is the
	// domain's own grounding: saturated above one (one waiting op keeps the
	// limiter busy, a second is backlog; PN 2026-12-05). Waiting for the
	// executor is not backlog and is not counted (PN 2026-12-08). The ops
	// counted have passed their gate and wait only on permits, which drain
	// on their own, so no gate waits on a gate. Skim values are counted per
	// scope instead (runScope.unskimmed): they wait on the scope's pumping,
	// which only the scope's own parties may wait on.
	// The bound is soft: a gate checks the count and the dispatch counts
	// itself after, so submitters that pass in the same instant all count
	// (PN 2026-12-06). A top-level dispatch leaves the count while its
	// goroutine runs a helped body in a limiter wait (blockAttendant): until
	// that returns, its start needs that goroutine (PN 2026-12-05).
	permitWaiting backlog

	// instanceWaiting has the bodies that wait for the instance of a [NewFunnel]
	// of the domain. They are counted, and parked. They do not hold back a submit that
	// the accumulate that has the instance may itself wait for (ctxMeta.needed): an
	// instance cannot be lent, as permits can.
	instanceWaiting backlog

	// groundings is the grounding set: the bottlenecks the domain's bodies
	// have blocked at. Every submit reads it, and a read writes nothing (see
	// find). mu serializes the changes: a member joins or leaves.
	groundings walklist.List[*groundingNode]
	mu         sync.Mutex

	// removals counts the nodes that left groundings.
	removals atomic.Uint64
}

// groundingNode is a member of one Regulator's grounding set. Every Regulator
// takes its nodes from the one pool, so a node that leaves a set may turn up
// in another's while a submit still reads it.
type groundingNode struct {
	walklist.Link[*groundingNode]
	member atomic.Pointer[backlog] // nil only in the pool
}

// Reset implements [omnipool.Resetter]. The Link stays: a late read of the
// node may still use it.
func (n *groundingNode) Reset() { n.member.Store(nil) }

var groundingNodePool = omnipool.For[groundingNode]()

// find returns a member of the grounding set that is accepts, or nil. It
// reads without a lock, so a node that it stands on may leave the set and
// join another Regulator's, and lead it there. Every node is counted in
// removals between its leaving and its reuse, so if the count is the same
// after the walk, the walk saw only members of this set. If not, it walks
// again under the lock.
func (r *Regulator) find(is func(*backlog) bool) *backlog {
	if r.groundings.Empty() {
		return nil
	}
	removals := r.removals.Load()
	b := r.walk(is)
	if r.removals.Load() == removals {
		return b
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.walk(is)
}

func (r *Regulator) walk(is func(*backlog) bool) *backlog {
	for n := r.groundings.Front(); n != nil; n = r.groundings.Next(n) {
		if b := n.member.Load(); b != nil && is(b) {
			return b
		}
	}
	return nil
}

// learn adds b to the grounding set, if it is not there: a body of the
// domain blocked at b on a submit (WORKING_NOTES "GATE PER OP", PN
// 2026-11-30). Nil-safe: a body outside any domain teaches nothing.
func (r *Regulator) learn(b *backlog) {
	isB := func(m *backlog) bool { return m == b }
	if r == nil || r.find(isB) != nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.walk(isB) != nil {
		return
	}
	// A scope's skim backlog is held by reference while it is a member, so a
	// recycled scope never stands for a later one; prune drops it.
	if b.scope != nil {
		b.scope.AddRef()
	}
	n := groundingNodePool.Get()
	n.member.Store(b)
	r.groundings.Push(n)
}

// closedMember returns a closed grounding that a party of scope rs waits on,
// submitting to an op of r, or nil (nil-safe: an unregulated op never
// waits). turn is the backlog where the party has the turn, or nil: it
// passes that one. A skim submit's first hop is rs's skim backlog; any
// submit's next is the domain's own count; then the members r learned,
// skipping another scope's skim backlog, on which only that scope's parties
// wait (scope-local, PN 2026-12-06). Members found open leave the set: a
// grounding stays only while its resource has more than one waiting
// party (reading 2, PN 2026-11-30); a body that blocks there again teaches
// it again.
func (r *Regulator) closedMember(rs *runScope, skim bool, turn *backlog) *backlog {
	return r.closed(rs, skim, false, false, turn)
}

// closed is closedMember; intake is set for a top-level submit, which waits also while
// bodies are parked at a member (backlog.holdsIntake), and needed for a submit that does
// not wait at an instanceWaiting (ctxMeta.needed). A party that has a
// turn stops only at a saturated member: if parked bodies stopped it too, the
// parties of two members could hand their turns round and none would pass.
func (r *Regulator) closed(rs *runScope, skim, intake, needed bool, turn *backlog) *backlog {
	if r == nil {
		return nil
	}
	closed := func(b *backlog) bool {
		if b.instances && needed {
			return false
		}
		if intake && turn == nil {
			return b.holdsIntake()
		}
		return b != turn && b.saturated()
	}
	if skim && closed(&rs.unskimmed) {
		return &rs.unskimmed
	}
	if closed(&r.permitWaiting) {
		return &r.permitWaiting
	}
	if closed(&r.instanceWaiting) {
		return &r.instanceWaiting
	}
	stale := false
	b := r.find(func(b *backlog) bool {
		if (b.scope == nil || b.scope == rs) && closed(b) {
			return true
		}
		stale = stale || !b.busy()
		return false
	})
	if b == nil && stale {
		r.prune()
	}
	return b
}

// pruneStale removes the open members, if there are any.
func (r *Regulator) pruneStale() {
	if r.find(func(b *backlog) bool { return !b.busy() }) != nil {
		r.prune()
	}
}

// prune removes the open members from the grounding set.
func (r *Regulator) prune() {
	r.mu.Lock()
	defer r.mu.Unlock()
	var prev *groundingNode
	for n := r.groundings.Front(); n != nil; {
		next, b := r.groundings.Next(n), n.member.Load()
		if b.busy() {
			prev, n = n, next
			continue
		}
		if prev == nil {
			r.groundings.RemoveFront()
		} else {
			r.groundings.RemoveNext(prev)
		}
		r.removals.Add(1) // after the node left, and before its reuse (find)
		groundingNodePool.Release(n)
		if b.scope != nil {
			runScopePool.Release(b.scope)
		}
		n = next
	}
}

var nextRegulatorID atomic.Uint64

// NewRegulator returns a new, empty backpressure domain.
func NewRegulator() *Regulator {
	var pcs [1]uintptr
	runtime.Callers(2, pcs[:]) //nolint:mnd // runtime.Callers and NewRegulator
	return newRegulator(pcs[0])
}

func newRegulator(pc uintptr) *Regulator {
	r := &Regulator{id: nextRegulatorID.Add(1), pc: pc}
	r.self = r
	r.permitWaiting.init(nil)
	r.instanceWaiting.init(nil)
	r.instanceWaiting.instances = true
	return r
}

// PC returns the program counter of the call that made r: of [NewRegulator], or, for the
// default regulator of an op, of the New* call that made the op ([Launcher.PC]).
func (r *Regulator) PC() uintptr { return r.pc }

// learnChild teaches r, a waiter's domain, the Regulator of the op whose
// admission is headed by h: the waiter blocked submitting to that op.
func learnChild(r *Regulator, h *heldPermit) {
	if h.reg != nil && h.reg != r {
		r.learn(&h.reg.permitWaiting)
	}
}

// String names the regulator for traces and test output.
func (r *Regulator) String() string { return fmt.Sprintf("Regulator#%d", r.id) }

// RegulationOption is an option that chooses the [Regulator]. Whatever has one takes this option:
// the constructors of all ops, [Run] and [TryRun]. A nil option does nothing.
type RegulationOption interface {
	FunnelOption
	ResequencerOption
	isRegulationOption()
}

// regulatedBy and siteMove have shapes that an interface holds without an allocation, for
// siteMove if it is below 256. So helpers can collect options and forward them for free.
type regulatedBy struct{ r *Regulator }

func (regulatedBy) isRegulationOption()  {}
func (regulatedBy) isFunnelOption()      {}
func (regulatedBy) isResequencerOption() {}

type siteMove int

func (siteMove) isRegulationOption()  {}
func (siteMove) isFunnelOption()      {}
func (siteMove) isResequencerOption() {}

// RegulatedBy makes r the [Regulator] of the op or the call, in place of its
// site's. It panics if r is nil.
func RegulatedBy(r *Regulator) RegulationOption {
	if r == nil {
		panic("streampool: RegulatedBy(nil)")
	}
	return regulatedBy{r}
}

// RegulatedAtCaller moves the op's construction site n frames up from the
// code that called New*, so the op takes the regulator of that frame's call
// site. A helper that builds ops passes 1, and forwards the options its own
// caller gave it; the moves add up, so nested helpers compose. n = 0 does
// nothing; n < 0 panics. It moves the site of a call of [Run] in the same way.
func RegulatedAtCaller(n int) RegulationOption {
	if n < 0 {
		panic("streampool: RegulatedAtCaller with a negative n")
	}
	return siteMove(n)
}

// siteRegulators maps a construction site's program counter to its
// regulator. A site's entry is made once and kept for the process's life:
// the number of sites is bounded by the code.
var siteRegulators sync.Map // uintptr -> *Regulator

// resolveSite returns the op's regulator from its options, the one that the last
// RegulatedBy names, else the one of the construction site, and the program counter of
// that site ([HandlerError]). It must be called directly by the New* that builds the op,
// which makes that New*'s caller the third frame up from runtime.Callers.
func resolveSite[O any](opts []O) (reg *Regulator, pc uintptr) {
	var named *Regulator
	skip := 0
	for i := range opts {
		switch o := any(opts[i]).(type) {
		case regulatedBy:
			named = o.r.self
		case siteMove:
			skip += int(o)
		}
	}
	const callersToSite = 3 // runtime.Callers, resolveSite, New*
	var pcs [1]uintptr
	if runtime.Callers(callersToSite+skip, pcs[:]) == 0 {
		// A move past the top of the stack: the direct call site.
		runtime.Callers(callersToSite, pcs[:])
	}
	if named != nil {
		return named, pcs[0]
	}
	r, ok := siteRegulators.Load(pcs[0])
	if !ok {
		r, _ = siteRegulators.LoadOrStore(pcs[0], newRegulator(pcs[0]))
	}
	return r.(*Regulator), pcs[0] //nolint:forcetypeassert // the map holds only *Regulator
}
