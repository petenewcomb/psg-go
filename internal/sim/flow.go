// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package sim

import (
	"context"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/petenewcomb/streampool"
	"github.com/stretchr/testify/assert"
)

// FlowConfig controls the generation of WithFlow calls: with ScopeProb, a (sub)plan is
// wrapped in a streampool.WithFlow call carrying one value key and one tag
// follow-up (docs/decisions/flow-design.md). A plan that has one is steps-only with
// StepsOnlyProb: the call wraps just the plan's Steps — ending while
// dispatched work is still outstanding, so the follow-up fires ASYNC from the
// drain — instead of the whole run (steps and drain, follow-up fires inline at
// the end of the call).
type FlowConfig struct {
	ScopeProb     float64
	StepsOnlyProb float64
}

// flowExpect is one enclosing WithFlow call's observable contract, threaded to every
// body the plan runs. Expectations inherit dynamically at subjob entry by
// PROBING the ctx (flowExpectsForCtx) rather than statically: a subjob
// descending through a funnel FLUSH legitimately sees the ancestor's value
// severed while its tag presence survives the fan-in, and only the ctx knows
// which path was taken.
type flowExpect struct {
	key streampool.FlowKey[int]
	val int
	tag streampool.FlowTag
	// owner is the controller whose own WithFlow call this is.
	owner *controller
}

// flowState is the per-controller flow oracle state. Nil when the plan is
// without a WithFlow call of its own and no ancestor expectations survive at entry.
type flowState struct {
	expects   []flowExpect // enclosing contracts: own WithFlow call (if any) LAST
	own       bool         // this plan has a WithFlow call of its own
	stepsOnly bool         // own WithFlow call wraps only the Steps (follow-up fires async from the drain)
	fires     atomic.Int32
	inner     atomic.Int32 // runs of the follow-up inside the one that fires counts
	drained   atomic.Bool
	// carriers is the conservation oracle's model-unit count for the plan's OWN
	// flow: units the sim knows still carry the flow's riders — a dispatched
	// task until its body completes (startTask → launcher body exit), a
	// submitted skim item until its handler completes (submitTo → handler
	// exit), and a submitted funnel item until its instance's flush body
	// completes (submitTo → FlushFn exit, attributed per instance). Every sim
	// decrement happens-before the framework releases the corresponding rider
	// carrier, so at fire time the count MUST be zero — a nonzero read is a
	// premature fire (a carrier ref was dropped while its unit was still
	// outstanding). Asserted only when carrierAssert (no plan-baked
	// cancellation: teardown abandons units without running them, stranding
	// the sim-side count — the framework's own refs still release, unasserted).
	carriers      atomic.Int64
	carrierAssert bool

	// upTarget is the outermost ancestor that took an upward item carrying
	// this flow, or nil. The flow's end then waits for that ancestor to
	// handle the item, so the fire check moves to that ancestor's drain.
	upMu     sync.Mutex
	upTarget *controller
}

// noteUpTarget records that an item carrying this flow went up to tc.
func (fs *flowState) noteUpTarget(tc *controller) {
	if tc == nil {
		return
	}
	fs.upMu.Lock()
	if fs.upTarget == nil || tc.Plan.depth < fs.upTarget.Plan.depth {
		fs.upTarget = tc
	}
	fs.upMu.Unlock()
}

// flowRegistry lists the controllers of one run that own a flow, so that
// a body's ctx can be probed for them.
type flowRegistry struct {
	mu     sync.Mutex
	owners []*controller
	// dropAt is the number of owners at which add next drops those whose flow has ended.
	dropAt int

	// partitionInstances counts the instances of all partitions, and partitionEnds the
	// runs of their follow-up.
	partitionInstances, partitionEnds atomic.Int64
}

func (r *flowRegistry) add(c *controller) {
	const minDropAt = 64
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.owners) >= max(r.dropAt, minDropAt) {
		// A plan can have tens of thousands of flows, and each submit asks for all. Nothing
		// carries one whose follow-up has run. The slice is a new one, as scopesIn reads the
		// old one without the lock.
		var open []*controller
		for _, o := range r.owners {
			if o.flow.fires.Load() == 0 {
				open = append(open, o)
			}
		}
		r.owners = open
		r.dropAt = len(open) + max(len(open), minDropAt)
	}
	r.owners = append(r.owners, c)
}

// scopesIn returns the owners whose own tag ctx carries and for which keep
// is true.
func (r *flowRegistry) scopesIn(ctx context.Context, keep func(o *controller) bool) []*controller {
	r.mu.Lock()
	owners := r.owners
	r.mu.Unlock()
	var in []*controller
	for _, o := range owners {
		own := &o.flow.expects[len(o.flow.expects)-1]
		if keep(o) && own.tag.InFlow(ctx) {
			in = append(in, o)
		}
	}
	return in
}

// crowded reports whether so many flows are open that to ask for each of them at each
// submit takes longer than the plan: the tags of a ctx can be as many.
func (r *flowRegistry) crowded() bool {
	const limit = 1000
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.owners) > limit
}

// isAncestorOrSelf reports whether a is c or one of c's ancestors.
func isAncestorOrSelf(a, c *controller) bool {
	for ; c != nil; c = c.parent {
		if c == a {
			return true
		}
	}
	return false
}

// foreignScopes returns the owners of the flows that a unit dispatched in c with ctx
// carries, other than c's own and its ancestors': the flows of plans below
// that a value went up from. c's own flow is counted by carrierAdd; an
// ancestor's flow is held by the ancestor body that drives c. It returns
// nil when c or an ancestor can cancel: a cancel can drop a unit without
// running its body, and the count would stay up. Nor does it count while very many
// flows are open, where it would take most of the run. Not counting only weakens
// the carrier check, as with the carriers that a task does not count.
func (c *controller) foreignScopes(ctx context.Context) []*controller {
	if c.canCancel() || c.flowReg.crowded() {
		return nil
	}
	return c.flowReg.scopesIn(ctx, func(o *controller) bool { return !isAncestorOrSelf(o, c) })
}

// carry adjusts the carrier counts for one unit that carries v: this
// plan's own flow, and the foreign flows of the owners recorded on v.
func (c *controller) carry(v *simValue, delta int64) {
	c.carrierAdd(delta)
	for _, o := range v.carries {
		o.carrierAdd(delta)
	}
}

// canCancel reports whether c or one of its ancestors can cancel.
func (c *controller) canCancel() bool {
	for a := c; a != nil; a = a.parent {
		if a.Plan.CancelTriggerRunnerID >= 0 {
			return true
		}
	}
	return false
}

// checkFlowFired runs assertFlowFired now, or, when an item carrying the
// flow went up, gives it to the outermost ancestor that took one. That
// ancestor runs it after its own drain, when it has handled the item.
func (c *controller) checkFlowFired(t assert.TestingT) {
	c.checkFlowFiredAt(t, nil)
}

// checkFlowFiredAt runs the check if c's flow went no further up than at
// (nil: did not go up), else gives it to the ancestor it went up to.
func (c *controller) checkFlowFiredAt(t assert.TestingT, at *controller) {
	fs := c.flow
	fs.upMu.Lock()
	tc := fs.upTarget
	fs.upMu.Unlock()
	if tc == at {
		c.assertFlowFired(t)
		return
	}
	tc.deferredMu.Lock()
	tc.deferredFireChecks = append(tc.deferredFireChecks, c)
	tc.deferredMu.Unlock()
}

// runDeferredFireChecks runs the fire checks that descendants gave to c.
// Called after c's drain. A flow that a body of c sent further up since
// goes on to that ancestor.
func (c *controller) runDeferredFireChecks(t assert.TestingT) {
	c.deferredMu.Lock()
	checks := c.deferredFireChecks
	c.deferredFireChecks = nil
	c.deferredMu.Unlock()
	for _, d := range checks {
		d.checkFlowFiredAt(t, c)
	}
}

// carrierAdd adjusts the own-flow carrier count; a no-op when the plan has
// no WithFlow call of its own (nothing fires, nothing to guard).
func (c *controller) carrierAdd(delta int64) {
	if c.flow != nil && c.flow.own {
		c.flow.carriers.Add(delta)
	}
}

// flowStepsAsyncFires counts steps-only WithFlow calls whose follow-up had NOT yet
// fired when the call ended — i.e. the fire went through the asynchronous
// executor path rather than inline at the end of the call. Test observability only
// (TestFlowStepsOnlyScopeEndToEnd asserts the async path is actually
// exercised); an async fire completing between the end of the call and the read only
// undercounts, so the assertion stays sound.
var flowStepsAsyncFires atomic.Int64

// flowExpectsForCtx filters ancestor expectations by probing ctx at subjob
// entry: an expectation is inherited only if its key still reads present
// there (a flush-descended subjob sees it severed). A present key must carry
// the right value — anything else is misdelivery. The tag assertion rides
// with the kept value expectation; tags additionally survive fan-ins, so a
// severed value with a still-present tag is legal and simply drops the pair
// from value assertions (the union already has dedicated coverage).
func flowExpectsForCtx(ctx context.Context, t assert.TestingT, parent *controller) []flowExpect {
	if parent == nil || parent.flow == nil {
		return nil
	}
	chk := assert.New(t)
	var kept []flowExpect
	for _, e := range parent.flow.expects {
		v, ok := e.key.From(ctx)
		if !ok {
			continue // absent (e.g. a Disconnect root) — legal; a present key must match
		}
		chk.Equalf(e.val, v, "flow key misdelivery at subjob entry: got %d want %d", v, e.val)
		chk.Truef(e.tag.InFlow(ctx), "flow tag absent while its bundle value is present")
		kept = append(kept, e)
	}
	return kept
}

// assertFlowInBody asserts every enclosing WithFlow call's contract inside a
// launcher body, accumulate body, or skim handler: value present and
// correct, tag present. Launcher/accumulate bodies capture riders at
// dispatch, which always happens under the call. Skim handlers are covered
// by either route: under a whole-run call the drain runs inside it (the
// drive ctx carries the riders); under a steps-only call the drain runs
// AFTER the end of the call and the handler sees the ITEM's riders instead (a skim
// result is a flow continuation, CP-F7) — every sim item is submitted under
// the call, so the contract is the same.
func (c *controller) assertFlowInBody(ctx context.Context, t assert.TestingT, where string) {
	if c.flow == nil {
		return
	}
	chk := assert.New(inBody(t))
	for _, e := range c.flow.expects {
		v, ok := e.key.From(ctx)
		// The value of the plan's own WithFlow call, which is inside the scope, passes a flush
		// only in a partition.
		mayMiss := e.owner == c && len(c.Plan.Funnels) > 0
		chk.Truef(ok || mayMiss, "flow value absent in %s (Plan#%d)", where, c.Plan.ID)
		if ok {
			chk.Equalf(e.val, v, "flow value mismatch in %s (Plan#%d)", where, c.Plan.ID)
		}
		chk.Truef(e.tag.InFlow(ctx), "flow tag absent in %s (Plan#%d)", where, c.Plan.ID)
	}
}

// inBody strips a test value down to Errorf for assertions that run inside
// bodies. testify calls Helper on every assertion when the test value has
// one, and the standard library's Helper takes the test's mutex and walks
// the stack to record the frame — on the success path. Thousands of
// concurrent bodies then serialize on that one lock: 107 s of a 215 s
// plan were spent waiting there. Without a Helper method the success
// path touches nothing; a failure still reports through Errorf, and
// rapid prints the whole stack with it.
func inBody(t assert.TestingT) assert.TestingT { return bodyT{t} }

type bodyT struct{ t assert.TestingT }

func (b bodyT) Errorf(format string, args ...any) { b.t.Errorf(format, args...) }

// isPartition reports whether the plan's funnel at index i is a partition. Those with and
// those without In have both.
func isPartition(i int) bool { return i%4 == 1 || i%4 == 2 }

// partitionOptions are what each partition adds: a follow-up that counts the instances
// that have ended, and the value of the plan's own WithFlow call, which then passes a flush.
func (c *controller) partitionOptions() []streampool.FlowOption {
	opts := []streampool.FlowOption{streampool.FlowFollowUpFn(func(context.Context) error {
		c.flowReg.partitionEnds.Add(1)
		return nil
	})}
	if c.flow != nil && c.flow.own {
		own := &c.flow.expects[len(c.flow.expects)-1]
		opts = append(opts, own.key.Value(own.val))
	}
	return opts
}

// assertFlowInFlush asserts the fan-in contract inside a funnel Flush body: the values
// around the plan's scope are there, the value of the plan's own WithFlow call only if the
// partition has it, and the tags of all, since every item has them.
func (c *controller) assertFlowInFlush(ctx context.Context, t assert.TestingT, partition bool) {
	if c.flow == nil {
		return
	}
	chk := assert.New(inBody(t))
	for _, e := range c.flow.expects {
		v, ok := e.key.From(ctx)
		want := e.owner != c || partition
		chk.Equalf(want, ok, "flow value present at the flush (Plan#%d)", c.Plan.ID)
		if ok {
			chk.Equalf(e.val, v, "flow value mismatch at the flush (Plan#%d)", c.Plan.ID)
		}
		chk.Truef(e.tag.InFlow(ctx), "flow tag lost at the accumulate→flush fan-in (Plan#%d)", c.Plan.ID)
	}
}

// flowFollowUpFn builds the oracle follow-up for the plan's own WithFlow call. Fired
// exactly once per call (a single non-shared tag instance); the conservation
// assertion is that no sim-side model unit still carries the flow when it
// fires — every sim decrement happens-before the framework releases the
// corresponding rider carrier, so a nonzero count means a premature fire. The
// whole-run form additionally pins the fire after the drain returned (its
// call's end IS post-drain); the steps-only form cannot — a fire mid-drain is
// exactly the async behavior it exists to exercise.
func (c *controller) flowFollowUpFn(t assert.TestingT) func(context.Context) error {
	fs := c.flow
	chk := assert.New(t)
	return func(context.Context) error {
		chk.EqualValuesf(1, fs.inner.Load(),
			"flow follow-up fired before the one inside it had ended (Plan#%d)", c.Plan.ID)
		if fs.carrierAssert {
			chk.Zerof(fs.carriers.Load(),
				"flow follow-up fired with %d model carrier(s) outstanding (Plan#%d)",
				fs.carriers.Load(), c.Plan.ID)
		}
		if !fs.stepsOnly {
			chk.Truef(fs.drained.Load(),
				"flow follow-up fired before the plan drained (Plan#%d)", c.Plan.ID)
		}
		fs.fires.Add(1)
		return nil
	}
}

// scopeOptions are what the plan's own WithFlow call adds: its value, its tag with the oracle
// follow-up, and a follow-up inside that one, which has to end first. A funnel must keep
// that order when it takes in the two with an item.
func (c *controller) scopeOptions(t assert.TestingT, own *flowExpect) []streampool.FlowOption {
	return []streampool.FlowOption{
		own.key.Value(own.val),
		own.tag.FollowUpFn(c.flowFollowUpFn(t)),
		streampool.FlowFollowUpFn(func(ctx context.Context) error {
			chk := assert.New(inBody(t))
			v, _ := own.key.From(ctx)
			chk.Equalf(own.val, v, "flow value in the inner follow-up (Plan#%d)", c.Plan.ID)
			chk.Truef(own.tag.InFlow(ctx), "flow tag in the inner follow-up (Plan#%d)", c.Plan.ID)
			runtime.Gosched()
			c.flow.inner.Add(1)
			return nil
		}),
	}
}

// assertFlowFired asserts the nominal-end contract once the fire is due: the
// follow-up fires EXACTLY once (the oracle fn extends nothing, so its first
// firing is the true end) within a bounded wait. Called after the whole-run
// WithFlow call ends, or after the DRAIN for a steps-only call (whose fire is
// asynchronous — dispatched to the executor when the last carrier releases;
// the wave keep-alive makes the drain wait for it, except the flush ctx's
// adopted refs, which release just after the barrier drops — hence
// Eventually, not inline-deterministic).
func (c *controller) assertFlowFired(t assert.TestingT) {
	fs := c.flow
	chk := assert.New(t)
	// Generous bound: the executor-path firing normally lands in microseconds;
	// the wait only bites when the contract is violated.
	const fireWait = 10 * time.Second
	chk.Eventuallyf(func() bool { return fs.fires.Load() == 1 },
		fireWait, time.Millisecond,
		"flow follow-up fired %d times; want exactly 1 (Plan#%d)", fs.fires.Load(), c.Plan.ID)
}

// runWithFlowScope wraps a WHOLE-RUN plan's body (steps and drain) in its WithFlow call:
// it mints nothing (identities were minted in Run), registers the follow-up
// oracle, and asserts the nominal-end contract after the call ends. A
// steps-only call is made inside runInner instead (the call must end
// before the drain).
func (c *controller) runWithFlowScope(
	ctx context.Context, t assert.TestingT, body func(context.Context) error,
) error {
	fs := c.flow
	if fs == nil || !fs.own || fs.stepsOnly {
		return body(ctx)
	}
	own := &fs.expects[len(fs.expects)-1]
	err := streampool.WithFlow(ctx, body, c.scopeOptions(t, own)...)
	c.checkFlowFired(t)
	return err
}
