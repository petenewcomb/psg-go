// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"fmt"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/petenewcomb/streampool/internal/permits"
	"github.com/petenewcomb/streampool/internal/rdvq"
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

	// set is the grounding set: the bottlenecks the domain's bodies have
	// blocked at, as an immutable slice replaced on each change (read on
	// every submit, written only when a member joins or leaves). mu
	// serializes the writers.
	set atomic.Pointer[[]grounding]
	mu  sync.Mutex
}

// grounding is a resource whose saturation holds back a domain's intake: a
// limiter's permit pool, or a wave's pump. Saturated is a lock-free read;
// a party that waits for it to clear registers in SaturationWaiters,
// confirms with Saturated, and passes the wake on as it leaves while the
// resource stays unsaturated (release by chain).
type grounding interface {
	Saturated() bool
	SaturationWaiters() *rdvq.Waiters[permits.Wake]
}

// learn adds g to the grounding set, if it is not there: a body of the
// domain blocked at g on a submit (WORKING_NOTES "GATE PER OP", PN
// 2026-11-30). Nil-safe: a body outside any domain teaches nothing.
func (r *Regulator) learn(g grounding) {
	if r == nil || r.has(g) {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	cur := r.set.Load()
	if cur != nil && slices.Contains(*cur, g) {
		return
	}
	var next []grounding
	if cur != nil {
		next = slices.Clone(*cur)
	}
	next = append(next, g)
	r.set.Store(&next)
}

// has reports whether g is in the grounding set.
func (r *Regulator) has(g grounding) bool {
	cur := r.set.Load()
	return cur != nil && slices.Contains(*cur, g)
}

// saturatedMember returns a member of the grounding set that is saturated,
// or nil. Members found unsaturated leave the set: a grounding stays only
// while its resource has more than one waiting party (reading 2, PN
// 2026-11-30); a body that blocks there again teaches it again.
func (r *Regulator) saturatedMember() grounding {
	if r == nil {
		return nil
	}
	cur := r.set.Load()
	if cur == nil {
		return nil
	}
	stale := false
	for _, g := range *cur {
		if g.Saturated() {
			return g
		}
		stale = true
	}
	if stale {
		r.prune()
	}
	return nil
}

// prune removes the unsaturated members from the grounding set.
func (r *Regulator) prune() {
	r.mu.Lock()
	defer r.mu.Unlock()
	cur := r.set.Load()
	if cur == nil {
		return
	}
	next := slices.DeleteFunc(slices.Clone(*cur), func(g grounding) bool { return !g.Saturated() })
	if len(next) == len(*cur) {
		return
	}
	if len(next) == 0 {
		r.set.Store(nil)
		return
	}
	r.set.Store(&next)
}

var nextRegulatorID atomic.Uint64

// NewRegulator returns a new, empty backpressure domain.
func NewRegulator() *Regulator { return &Regulator{id: nextRegulatorID.Add(1)} }

// String names the regulator for traces and test output.
func (r *Regulator) String() string { return fmt.Sprintf("Regulator#%d", r.id) }

// Option configures an op at its construction. The zero Option does
// nothing.
type Option struct {
	reg  *Regulator
	skip int
}

// RegulatedBy makes r the op's [Regulator], in place of its construction
// site's. It panics if r is nil.
func RegulatedBy(r *Regulator) Option {
	if r == nil {
		panic("streampool: RegulatedBy(nil)")
	}
	return Option{reg: r}
}

// RegulatedAtCaller moves the op's construction site n frames up from the
// code that called New*, so the op takes the regulator of that frame's call
// site. A helper that builds ops passes 1, and forwards the options its own
// caller gave it; the moves add up, so nested helpers compose. n = 0 does
// nothing; n < 0 panics.
func RegulatedAtCaller(n int) Option {
	if n < 0 {
		panic("streampool: RegulatedAtCaller with a negative n")
	}
	return Option{skip: n}
}

// withCallerSkip returns opts with RegulatedAtCaller(1) appended, built in
// buf: a framework constructor that delegates to another passes it, so the
// identity stays on its own caller's site.
func withCallerSkip(buf *[4]Option, opts []Option) []Option {
	return append(append(buf[:0], opts...), RegulatedAtCaller(1))
}

// siteRegulators maps a construction site's program counter to its
// regulator. A site's entry is made once and kept for the process's life:
// the number of sites is bounded by the code.
var siteRegulators sync.Map // uintptr -> *Regulator

// resolveRegulator returns the op's regulator from its options: the one
// the last RegulatedBy names, else the one of the construction site. It
// must be called directly by the New* that builds the op, which makes that
// New*'s caller the third frame up from runtime.Callers.
func resolveRegulator(opts []Option) *Regulator {
	var named *Regulator
	skip := 0
	for _, o := range opts {
		if o.reg != nil {
			named = o.reg
		}
		skip += o.skip
	}
	if named != nil {
		return named
	}
	const callersToSite = 3 // runtime.Callers, resolveRegulator, New*
	var pcs [1]uintptr
	if runtime.Callers(callersToSite+skip, pcs[:]) == 0 {
		// A move past the top of the stack: the direct call site.
		runtime.Callers(callersToSite, pcs[:])
	}
	if r, ok := siteRegulators.Load(pcs[0]); ok {
		return r.(*Regulator) //nolint:forcetypeassert // the map holds only *Regulator
	}
	r, _ := siteRegulators.LoadOrStore(pcs[0], NewRegulator())
	return r.(*Regulator) //nolint:forcetypeassert // the map holds only *Regulator
}
