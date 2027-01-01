// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package sim

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/petenewcomb/streampool"
	"github.com/petenewcomb/streampool/internal/trace"

	"github.com/stretchr/testify/assert"
)

// Run executes the given Plan against the psg API via an adapter that
// translates the Plan's static structure onto Wave/Launcher/Skimmer/Funnel
// shapes. Real data routing uses Submit/TrySubmit.
func Run(ctx context.Context, t assert.TestingT, plan *Plan) error {
	stop := runProcs(ctx, plan.Procs)
	defer stop()
	return run(ctx, t, plan, nil, nil)
}

// run executes a Plan; parent is the enclosing controller when plan is a
// Subjob's nested Plan (enables cross-subjob limiter inheritance), nil at
// top level. pumpHolds is what the body that runs it holds, and so has while it
// runs the plan's skim handlers.
func run(ctx context.Context, t assert.TestingT, plan *Plan, parent *controller, pumpHolds []activeLimit) error {
	traceRegion := "sim.Run"
	defer trace.StartRegion(ctx, traceRegion).End()
	trace.Logf(ctx, traceRegion, "%v", plan)

	var cancel context.CancelFunc
	if plan.CancelTriggerRunnerID >= 0 {
		// Plan-baked mid-flight cancellation: the designated launcher's body
		// (see newLauncher) calls c.cancel while holding its permit, with
		// siblings likely blocked acquiring the shared limiter. It cancels
		// the plan's scope.
		ctx, cancel = context.WithCancel(ctx)
	}
	// Each plan runs in a scope of its own: a subjob's scope is opened by the
	// body or handler that runs it, and its wave drains in controller.Run;
	// Run's own drain then finds nothing left, or frees what a cancel
	// left queued.
	var runErr error
	var flows *flowRegistry
	err := runScope(ctx, plan, func(ctx context.Context) error {
		c := newController(plan, streampool.NewWave(ctx), parent)
		flows = c.flowReg
		c.cancel = cancel
		// Not with other pumps: the body's permits are lent while any of its
		// goroutines waits. Not in a plan that is cancelled: a pump that cannot
		// get its permits back goes on without them.
		if plan.Pumps == 0 && cancel == nil {
			c.pumpHolds = pumpHolds
		}
		runErr = c.Run(ctx, t)
		return runErr
	})
	if parent == nil {
		// Only here: an instance of a plan below can have submitted to this scope.
		assert.Equal(t, flows.partitionInstances.Load(), flows.partitionEnds.Load(),
			"the follow-ups of the partitions run once for each instance")
	}
	if cancel != nil && ctx.Err() != nil {
		// The planned cancel ended the scope: its cause is expected, and the
		// plan's own result is what counts.
		return runErr
	}
	return err
}

// newController builds the per-Plan runtime adapter state. parent is the
// enclosing controller for a Subjob's nested Plan, nil at top level.
func newController(plan *Plan, wave streampool.Wave, parent *controller) *controller {
	reg := &flowRegistry{}
	if parent != nil {
		reg = parent.flowReg
	}
	return &controller{
		Plan:                 plan,
		Wave:                 wave,
		parent:               parent,
		flowReg:              reg,
		TaskLimiters:         make([]streampool.Limiter, len(plan.TaskLimiters)),
		TaskWeightedLimiters: make([]streampool.WeightedLimiter, len(plan.TaskLimiters)),
		Skimmers:             make([]*streampool.Skimmer[*simValue], len(plan.Skimmers)),
		Funnels:              make([]streampool.Funnel[*simValue], len(plan.Funnels)),
		taskLimiterTrackers:  make([]*limiterTracker, len(plan.TaskLimiters)),
		skimmerInvocations:   make([]atomic.Int64, len(plan.Skimmers)),
	}
}

// limiterTracker measures observed *active* concurrency for one Plan
// limiter: bodies enter() at start and exit() at end, and additionally
// exit()/enter() around driving a subwave — the span over which the
// framework suspends the body's permit (docs/limiter-suspend-resume.md,
// "Measuring concurrency under suspension"). Shared by pointer with
// subjob controllers when the underlying limiter is inherited, so the
// observed-max assertion covers the joint topology (split counters would
// each check a subset and could miss a joint violation).
type limiterTracker struct {
	cur atomic.Int64
	max atomicMaxInt64
}

// enter/exit take the body's permit weight (1 for a plain limiter), so the
// tracker measures the max concurrent WEIGHT held — which the framework caps at
// the ceiling exactly as it caps a plain count.
func (lt *limiterTracker) enter(weight int64) {
	lt.max.UpdateMax(lt.cur.Add(weight))
}

func (lt *limiterTracker) exit(weight int64) {
	lt.cur.Add(-weight)
}

// activeLimit pairs one of a body's bound limiters with the weight it holds there. A
// multi-limiter body carries several; the set is threaded down so a Subjob step can drop
// (and restore) the body's contribution to EVERY bound limiter while it drives a subwave.
type activeLimit struct {
	tracker *limiterTracker
	weight  int64
}

// simValue is the uniform value type that flows through all sim ops.
// Carries minimal metadata for assertion-checking.
type simValue struct {
	OriginRunnerID int
	DispatchTime   time.Time
	// carries lists the owners of the foreign flows that this submitted unit carries
	// (foreignScopes); each submit takes its own copy of the value.
	carries []*controller
	// accumulated is set when a funnel's accumulate has the submitted copy.
	accumulated bool
}

// controller is the per-Plan runtime adapter state. Owns the psg API
// objects backing the Plan's static vocabulary.
type controller struct {
	Plan         *Plan
	Wave         streampool.Wave
	TaskLimiters []streampool.Limiter
	// TaskWeightedLimiters[i] is non-nil iff TaskLimiters[i] is weighted; the
	// launcher binds it via WithWeightLimits with a per-runner weigher. The
	// plain TaskLimiters[i] slot is left zero for a weighted entry.
	TaskWeightedLimiters []streampool.WeightedLimiter
	Skimmers             []*streampool.Skimmer[*simValue]
	Funnels              []streampool.Funnel[*simValue]
	// Launchers holds one streampool.TaskLauncher per Plan Launcher. The
	// closure inside each runs the runner's Body Func, which Submits
	// directly to downstream Skimmers/Funnels.
	Launchers []streampool.TaskLauncher

	limitersOnce sync.Once

	// parent is the enclosing controller when this Plan runs as a
	// Subjob; nil at top level. Read-only after construction; used by
	// ensurePools to alias inherited limiters and trackers.
	parent *controller
	// upwardReceived marks a controller whose sinks took a SubmitUp from a
	// descendant plan: its per-skimmer max-invocation bounds do not count
	// those values, so the max check is skipped (the min check stands).
	upwardReceived atomic.Bool
	// flowReg is shared by every controller of one run.
	flowReg *flowRegistry
	// deferredFireChecks are descendants' flow fire checks that wait for
	// this plan's drain (checkFlowFired).
	deferredMu         sync.Mutex
	deferredFireChecks []*controller

	// cancel is non-nil only when this Plan is baked for mid-flight
	// cancellation (Plan.CancelTriggerRunnerID >= 0); the trigger
	// launcher's body invokes it. Idempotent (context.CancelFunc).
	cancel context.CancelFunc

	taskLimiterTrackers []*limiterTracker
	skimmerInvocations  []atomic.Int64
	// pumpHolds is counted while a skim handler runs: the pumping body has its
	// permits then.
	pumpHolds []activeLimit
	StartTime time.Time
	// flushing counts the flushes that run in Wave, and lastFlushEnd is the end of
	// the last one: they run one at a time.
	flushing     atomic.Int32
	lastFlushEnd time.Time

	// flow is the flow oracle state (internal/sim/flow.go); nil when
	// this plan has no WithFlow call of its own and no ancestor expectation survives at entry.
	flow *flowState
}

func (c *controller) Run(ctx context.Context, t assert.TestingT) error {
	// Flow oracle setup: probe inherited expectations from the entry
	// ctx (a flush-descended subjob sees severed values), then mint the
	// identities of this plan's own WithFlow call when it has one.
	expects := flowExpectsForCtx(ctx, t, c.parent)
	if c.Plan.Flow {
		expects = append(expects, flowExpect{
			key:   streampool.NewFlowKey[int](),
			val:   c.Plan.ID,
			tag:   streampool.NewFlowTag(),
			owner: c,
		})
	}
	if len(expects) > 0 {
		c.flow = &flowState{
			expects:   expects,
			own:       c.Plan.Flow,
			stepsOnly: c.Plan.Flow && c.Plan.FlowSteps,
			// The carrier conservation oracle holds only when every dispatched
			// unit completes; plan-baked cancellation abandons units without
			// running them, stranding the sim-side count.
			carrierAssert: c.Plan.Flow && c.Plan.CancelTriggerRunnerID < 0,
		}
		if c.Plan.Flow {
			c.flowReg.add(c)
		}
	}
	return c.runWithFlowScope(ctx, t, func(ctx context.Context) error {
		return c.runInner(ctx, t)
	})
}

func (c *controller) runInner(ctx context.Context, t assert.TestingT) error {
	traceRegion := "sim.controller.Run"
	c.StartTime = time.Now()

	c.ensurePools()

	// Construct Skimmers and Funnels against the scope. Order matters:
	// Funnels reference Skimmers (in body Submits), so Skimmers must
	// exist first.
	// Alternate explicit-wave (even idx) vs nil-wave (odd idx) to
	// exercise both the bound-wave path and the nil-sentinel
	// ctx-resolution path. Nil-wave ops resolve the dispatching wave
	// from the ctx at Submit time (top-level ctx, or the worker-
	// stamped ctx inside task / accumulate bodies).
	for i, g := range c.Plan.Skimmers {
		gp := g
		idx := i
		var w streampool.Wave
		if i%2 == 0 {
			w = c.Wave
		}
		skimmer := streampool.NewSkimmer(c.newSkimmerHandler(t, gp, idx)).In(w)
		c.Skimmers[i] = &skimmer
	}
	// The same alternation for Funnels.
	for i, cmb := range c.Plan.Funnels {
		newFunnel := streampool.NewFunnel[*simValue]
		if cmb.Multi {
			newFunnel = streampool.NewMultiFunnel[*simValue]
		}
		c.Funnels[i] = newFunnel(c.newFunnelFactory(t, cmb, isPartition(i)))
		if isPartition(i) {
			c.Funnels[i] = c.Funnels[i].Partition(c.partitionOptions()...)
		}
		if i%2 == 0 {
			c.Funnels[i] = c.Funnels[i].In(c.Wave)
		}
	}
	// Construct Launchers after Funnels/Skimmers so the bodies can
	// reference them via Submit. Launcher Bodies may StartTask other
	// runners, but only after the entire array is populated (a runner's
	// Body never runs during construction).
	// Alternate explicit-wave (even idx) vs nil-wave (odd idx) for
	// Launchers too — same rationale as the Skimmer construction
	// above.
	c.Launchers = make([]streampool.TaskLauncher, len(c.Plan.Launchers))
	for i, runner := range c.Plan.Launchers {
		c.Launchers[i] = c.newLauncher(t, runner, i%2 == 0)
	}

	// Execute top-level Steps. A steps-only WithFlow call wraps EXACTLY this
	// loop: the call ends with dispatched work still outstanding, so the
	// follow-up fires asynchronously (the flowFireWork executor path) when
	// the last carrier releases during the drain below.
	chk := assert.New(t)
	stepsOn := func(ctx context.Context, pump int) {
		for i, step := range c.Plan.Steps {
			if c.Plan.stepPump(i) != pump {
				continue
			}
			if trace.IsEnabled() {
				trace.Logf(ctx, traceRegion, "%v step %d/%d: %T", c.Plan, i+1, len(c.Plan.Steps)+1, step)
			}
			c.executeStep(ctx, t, step)
		}
	}
	var pumpsDone sync.WaitGroup
	runCtx := ctx
	runSteps := func(ctx context.Context) error {
		if c.Plan.Forest {
			c.runTrees(ctx, t)
			return nil
		}
		var stepsDone sync.WaitGroup
		stepsDone.Add(1) // the plan's own steps
		c.runPumps(ctx, runCtx, t, stepsOn, &stepsDone, &pumpsDone)
		stepsOn(ctx, 0)
		stepsDone.Done()
		stepsDone.Wait()
		return nil
	}
	if fs := c.flow; fs != nil && fs.own && fs.stepsOnly {
		own := &fs.expects[len(fs.expects)-1]
		err := streampool.WithFlow(ctx, runSteps, c.scopeOptions(t, own)...)
		// runSteps and the oracle fn both return nil; an inline fire at the end
		// of the call (all work already complete) is legal and also error-free.
		chk.NoErrorf(err, "steps-only WithFlow call returned an error (Plan#%d)", c.Plan.ID)
		if fs.fires.Load() == 0 {
			flowStepsAsyncFires.Add(1) // fire still pending at the end of the call → async path
		}
	} else {
		_ = runSteps(ctx)
	}

	// Drain.
	c.skimUntilDone(ctx, t, c.Wave.Drain)
	pumpsDone.Wait()
	if c.flow != nil {
		c.flow.drained.Store(true)
		if c.flow.own && c.flow.stepsOnly {
			// The steps-only WithFlow call ended before the drain; its async fire is
			// due now that the wave has drained (the wave keep-alive makes the
			// drain wait for a dispatched fire; only the flush ctx's adopted
			// refs can release just after the barrier — see assertFlowFired).
			c.checkFlowFired(t)
		}
	}
	c.runDeferredFireChecks(t)

	// Per-Skimmer sink-invocation bounds.
	for i, want := range c.Plan.MinSkimmerInvocations {
		got := c.skimmerInvocations[i].Load()
		chk.GreaterOrEqualf(got, int64(want),
			"Plan#%d Skimmer#%d min invocations (got %d, want >=%d)",
			c.Plan.ID, c.Plan.Skimmers[i].ID, got, want)
	}
	for i, want := range c.Plan.MaxSkimmerInvocations {
		if c.upwardReceived.Load() {
			break
		}
		got := c.skimmerInvocations[i].Load()
		chk.LessOrEqualf(got, int64(want),
			"Plan#%d Skimmer#%d max invocations (got %d, want <=%d)",
			c.Plan.ID, c.Plan.Skimmers[i].ID, got, want)
	}
	// Per-Limiter aggregate concurrency: observed max must not exceed
	// configured permits. Inherited limiters are skipped — the tracker
	// is shared with (and asserted by) the owning ancestor plan, whose
	// run encloses this one.
	for i, lim := range c.Plan.TaskLimiters {
		if lim.InheritFromParent >= 0 {
			continue
		}
		observed := c.taskLimiterTrackers[i].max.Load()
		chk.LessOrEqualf(observed, int64(lim.Permits),
			"TaskLimiter#%d observed concurrency %d > permits %d", lim.ID, observed, lim.Permits)
	}
	// Path-duration lower bound: total elapsed wall-clock must be at
	// least MaxPathDuration. Only enforced in Deterministic mode where
	// SelfTime distributions are collapsed to their Med values; in
	// probabilistic mode the per-invocation draws can come in below
	// Med.
	if c.Plan != nil && (c.Plan.MaxPathDuration > 0) {
		elapsed := time.Since(c.StartTime)
		chk.GreaterOrEqualf(elapsed, c.Plan.MaxPathDuration,
			"elapsed %v < MaxPathDuration %v", elapsed, c.Plan.MaxPathDuration)
	}

	return nil
}

// ensurePools lazily constructs the limiters of the Plan.
func (c *controller) ensurePools() {
	c.limitersOnce.Do(func() {
		for i, lim := range c.Plan.TaskLimiters {
			if c.parent != nil && lim.InheritFromParent >= 0 {
				// Shared limiter across the subjob boundary: alias the
				// parent's streampool.Limiter AND its tracker so permits and the
				// observed-max assertion both cover the joint topology.
				c.TaskLimiters[i] = c.parent.TaskLimiters[lim.InheritFromParent]
				c.TaskWeightedLimiters[i] = c.parent.TaskWeightedLimiters[lim.InheritFromParent]
				c.taskLimiterTrackers[i] = c.parent.taskLimiterTrackers[lim.InheritFromParent]
				continue
			}
			if lim.Weighted {
				c.TaskWeightedLimiters[i] = streampool.NewWeightedSemaphore(lim.Permits)
			} else {
				c.TaskLimiters[i] = streampool.NewSemaphore(lim.Permits)
			}
			c.taskLimiterTrackers[i] = &limiterTracker{}
		}
	})
}

// executeStep dispatches a top-level Step.
func (c *controller) executeStep(ctx context.Context, t assert.TestingT, step Step) {
	chk := assert.New(t)
	switch s := step.(type) {
	case StartTask:
		c.startTask(ctx, t, s.RunnerIndex)
	case Submit:
		c.submitFresh(ctx, t, s)
	case SelfTime:
		// Top-level SelfTime is unusual but allowed.
		_ = s.wait(ctx)
	case Subjob:
		c.runSubjob(ctx, t, s, nil)
	case Lull:
		_ = s.wait(ctx)
	default:
		chk.Fail(fmt.Sprintf("unknown Step type %T", step))
	}
}

// runSubjob executes a Subjob step by spinning up a fresh streampool.Wave and
// recursing into Run with the nested Plan. This exercises cross-wave
// boundary code (a key race-coverage objective).
func (c *controller) runSubjob(ctx context.Context, t assert.TestingT, s Subjob, active []activeLimit) {
	if s.Plan == nil {
		return
	}
	if !c.rollProb(s.Prob) {
		return
	}
	err := run(ctx, t, s.Plan, c, active)
	if classify(err) == dispFail {
		assert.New(t).NoError(err)
	}
}

// bindLimiters resolves an op's limiter binding — parallel indexes and weights
// into one limiter family (task or funnel) — into what the op binds and what
// its body tracks: one activeLimit per binding (the tracker and the weight the
// body holds there), the plain limiters for WithLimits, and the weighted ones
// wrapped in a constant weigher over T for WithWeightLimits. Hand-built plans
// may omit weights: plain, weight 1.
func bindLimiters[T any](
	limiters []streampool.Limiter, weighted []streampool.WeightedLimiter, trackers []*limiterTracker,
	idxs, weights []int,
) (actives []activeLimit, plain []streampool.Limiter, wLimits []streampool.WeightLimiter[T]) {
	actives = make([]activeLimit, 0, len(idxs))
	for k, limIdx := range idxs {
		weight := 1
		if k < len(weights) {
			weight = weights[k]
		}
		//nolint:gosec // G115: weight is a small positive plan value bounded by permits
		actives = append(actives, activeLimit{tracker: trackers[limIdx], weight: int64(weight)})
		if wl := weighted[limIdx]; wl != nil {
			w := weight // per-binding constant weigher
			wLimits = append(wLimits, streampool.NewWeightLimiter(wl, func(T) int { return w }))
		} else {
			plain = append(plain, limiters[limIdx])
		}
	}
	return actives, plain, wLimits
}

// newLauncher constructs the streampool.TaskLauncher that backs a Plan
// Launcher. The task body walks the Plan's Body Func; Submits go
// directly to downstream sinks (Funnels/Skimmers) via Submit, and
// StartTask is skipped because the current API forbids dispatching new
// work from a task body.
func (c *controller) newLauncher(t assert.TestingT, runner *Launcher, bindWave bool) streampool.TaskLauncher {
	// Concurrency tracking: bump the TaskLimiter tracker on entry to the
	// task body, decrement on exit; the tracker also rides down the Func
	// walk so Subjob steps can drop the contribution while the body
	// drives the subwave. Used by the per-Limiter max-concurrency
	// assertion in Run.
	// Bind every task limiter this runner draws (joint AND-composition), each with its
	// own per-limiter weight and concurrency tracker.
	actives, limits, wLimits := bindLimiters[struct{}](
		c.TaskLimiters, c.TaskWeightedLimiters, c.taskLimiterTrackers, runner.LimiterIndexes, runner.LimiterWeights)
	body := streampool.NewTask(func(ctx context.Context) error {
		// Carrier oracle: this body's unit was counted at startTask; it stops
		// carrying the flow when the body completes (the framework's
		// rider release strictly follows).
		defer c.carrierAdd(-1)
		for _, a := range actives {
			a.tracker.enter(a.weight)
		}
		defer func() {
			for _, a := range actives {
				a.tracker.exit(a.weight)
			}
		}()
		// Plan-baked structural cancellation trigger: this designated
		// launcher's body cancels the subwave while holding its permit,
		// with siblings likely blocked acquiring the shared limiter. The
		// leak surfaces only when scheduling lands the cancel in a blocked
		// acquire's grant window.
		if c.cancel != nil && runner.ID == c.Plan.CancelTriggerRunnerID {
			c.cancel()
		}
		c.assertFlowInBody(ctx, t, "launcher body")
		v := &simValue{OriginRunnerID: runner.ID, DispatchTime: time.Now()}
		if err := c.executeFuncInTask(ctx, t, runner.Body, v, actives); err != nil {
			return err
		}
		if c.shouldReturnError(runner.Body) {
			return ExpectedHandlerError{OpKind: "Launcher", OpID: runner.ID}
		}
		return nil
	})
	var w streampool.Wave
	if bindWave {
		w = c.Wave
	}
	return streampool.NewLauncher(body).WithLimits(limits...).WithWeightLimits(wLimits...).In(w)
}

// disposition tells an op driver how to react to an error returned by a psg
// operation.
type disposition int

const (
	dispDone    disposition = iota // completed (err == nil)
	dispRetry                      // injected handler error: work was Free'd, re-drive
	dispAbandon                    // cancellation / wave teardown: stop without completing
	dispFail                       // unexpected: fail the test
)

// classify maps an error from a psg operation to a driver disposition. It is
// the single point that decides which errors the sim tolerates as expected
// disruptions: injected handler errors (re-drive — the work was Free'd, not
// queued) and cancellation / wave-done (abandon — the op legitimately did not
// complete). Anything else is a real failure. dispAbandon is dormant until a
// disruption (e.g. mid-run cancellation) is injected; absent that, these
// errors never surface here.
func classify(err error) disposition {
	var expected ExpectedHandlerError
	switch {
	case err == nil:
		return dispDone
	case errors.As(err, &expected):
		return dispRetry
	case errors.Is(err, context.Canceled),
		errors.Is(err, context.DeadlineExceeded),
		errors.Is(err, streampool.ErrWaveDone):
		return dispAbandon
	default:
		return dispFail
	}
}

// startTask dispatches a Plan Launcher. The Launcher was pre-built
// in Run(); Start can return an ExpectedHandlerError from internal
// backpressure-yielding (a previously-queued sink handler returned an
// injected error). In that case the work was Free()'d and NOT queued;
// retry until Start either succeeds or returns a non-injected error.
func (c *controller) startTask(ctx context.Context, t assert.TestingT, runnerIdx int) {
	chk := assert.New(inBody(t))
	runner := &c.Launchers[runnerIdx]
	// Carrier oracle: the dispatched task carries the flow from here
	// until its body completes (the body's own defer decrements). A retry
	// keeps the count (the freed work never ran; the retry re-dispatches the
	// same unit); a dispatch that ends any other way than success gives it
	// back (no body will run).
	c.carrierAdd(1)
	for {
		// Top-level dispatch binds the wave (a bare top-level ctx carries no ambient
		// wave). Nil-wave launchers stay exercised for their in-body submits.
		err := runner.In(c.Wave).Start(ctx)
		d := classify(err)
		if d == dispRetry {
			continue
		}
		if d == dispFail {
			chk.NoError(err)
		}
		if d != dispDone {
			c.carrierAdd(-1)
		}
		return
	}
}

// submitUp routes one fresh value from this (subjob) body into a sink of the
// ancestor plan s.Levels above, using the body's own ctx: an upward submit,
// which relays through the pumps of the scopes on the way (WORKING_NOTES
// "UPWARD RELAY").
// Only the ancestor's upward targets are candidates (computeUpwardTargets).
func (c *controller) submitUp(ctx context.Context, t assert.TestingT, s SubmitUp) {
	tc := c
	for i := 0; i < s.Levels && tc != nil; i++ {
		tc = tc.parent
	}
	if tc == nil {
		return
	}
	targets := func(k SinkKind) []int {
		if k == SinkFunnel {
			return tc.Plan.upwardFunnels
		}
		return tc.Plan.upwardSkimmers
	}
	kind := s.Kind
	if len(targets(kind)) == 0 {
		kind = SinkFunnel + SinkSkimmer - kind
	}
	ts := targets(kind)
	if len(ts) == 0 {
		return
	}
	tc.upwardReceived.Store(true)
	// The fire check of each flow that the item takes up moves to tc.
	below := c.flowReg.scopesIn(ctx, func(o *controller) bool {
		return o != tc && isAncestorOrSelf(tc, o)
	})
	for _, o := range below {
		o.flow.noteUpTarget(tc)
	}
	tc.submitTo(ctx, t, kind, ts[s.Pick%len(ts)], &simValue{DispatchTime: time.Now()}, nil, true, false)
}

// submitFresh handles a top-level Submit by constructing a fresh
// simValue (no upstream context) and Submit-ing it to the target sink.
func (c *controller) submitFresh(ctx context.Context, t assert.TestingT, s Submit) {
	v := &simValue{DispatchTime: time.Now()}
	c.submitTo(ctx, t, s.SinkKind, s.SinkIndex, v, nil, false, false)
}

// submitTo routes a value into a Plan-level sink — a thin wrapper around
// the op's Submit.
// Retry on ExpectedHandlerError covers the case where Submit yields
// for backpressure and a previously-queued sink handler returns an
// injected error.
func (c *controller) submitTo(
	ctx context.Context, t assert.TestingT, kind SinkKind, idx int, v *simValue, valErr error, upward, inTask bool,
) {
	chk := assert.New(inBody(t))
	// Carrier oracle: the submitted item carries the flow from here until
	// its skim handler completes (handler defer) or its funnel instance's flush
	// body completes (per-instance count in newFunnelFactory). Retry keeps the
	// count (the freed submit never queued; the loop re-submits the same item);
	// any other non-success gives it back.
	u := *v
	u.carries = c.foreignScopes(ctx)
	v = &u
	c.carry(v, 1)
	for {
		var err error
		switch kind {
		case SinkFunnel:
			u.accumulated = false
			f := c.Funnels[idx]
			if upward {
				f = f.In(c.Wave) // as for a skimmer, below
			}
			err = f.SubmitResult(ctx, v, valErr)
			if err == nil && inTask {
				// The accumulate ran on this goroutine, or on that of an earlier
				// submit that this one waited for; only a submit that may not wait
				// leaves its value.
				chk.True(u.accumulated, "a task's submit returned before its accumulate")
			}
		case SinkSkimmer:
			sk := *c.Skimmers[idx]
			if upward {
				// An upward submit names its wave: an unbound skimmer would
				// resolve the submitter's own wave and never go up.
				sk = sk.In(c.Wave)
			}
			err = sk.SubmitResult(ctx, v, valErr)
		default:
			chk.Fail(fmt.Sprintf("unknown SinkKind %v", kind))
			c.carry(v, -1)
			return
		}
		d := classify(err)
		if d == dispRetry {
			continue
		}
		if d == dispFail {
			chk.NoError(err)
		}
		if d != dispDone {
			c.carry(v, -1)
		}
		return
	}
}

// newSkimmerHandler builds the handler function for a Plan Skimmer —
// walks its Handle Func, accounting invocations. Upstream errors
// (valErr) are NOT propagated back; the streampool.Handler returns either nil or
// its own injected ExpectedHandlerError:
// errors flow alongside values into the handler for it to act on, but
// the handler doesn't re-propagate them — that would short-circuit
// the framework's drain and cause subsequent queued work to be lost.
func (c *controller) newSkimmerHandler(
	t assert.TestingT, g *Skimmer, idx int,
) streampool.HandlerFunc[*simValue] {
	return func(ctx context.Context, v *simValue, valErr error) error {
		_ = valErr
		// Carrier oracle: one invocation consumes one submitted item (counted
		// in submitTo); it stops carrying the flow when the handler
		// completes (the framework's rider release strictly follows).
		defer c.carry(v, -1)
		c.skimmerInvocations[idx].Add(1)
		for _, a := range c.pumpHolds {
			a.tracker.enter(a.weight)
		}
		defer func() {
			for _, a := range c.pumpHolds {
				a.tracker.exit(a.weight)
			}
		}()
		c.assertFlowInBody(ctx, t, "skim handler")
		if err := c.executeFunc(ctx, t, g.Handle, v, c.pumpHolds); err != nil {
			return ExpectedHandlerError{OpKind: opNameSkimmer, OpID: g.ID, Err: err}
		}
		if c.shouldReturnError(g.Handle) {
			return ExpectedHandlerError{OpKind: opNameSkimmer, OpID: g.ID}
		}
		return nil
	}
}

// newFunnelFactory builds the accumulator factory of a funnel. Accumulate and Flush
// walk their Funcs' Steps; downstream Submits go through submitTo. It checks that an
// instance is used by one goroutine at a time, that a NewFunnel has one instance, and
// that a flush with a deadline is not late. Every second funnel with a deadline postpones
// each instance's flush once, when it is asked.
func (c *controller) newFunnelFactory(
	t assert.TestingT, cmb *Funnel, partition bool,
) streampool.AccumulatorFactory[*simValue] {
	var accumulating atomic.Int32 // in the whole funnel
	return streampool.NewAccumulatorFactory(func() streampool.Accumulator[*simValue] {
		if partition {
			c.flowReg.partitionInstances.Add(1)
		}
		var inUse atomic.Int32
		use := func() (done func()) {
			assert.Equal(t, int32(1), inUse.Add(1), "%v: an instance is used twice at once (Plan#%d)", cmb, c.Plan.ID)
			return func() { inUse.Add(-1) }
		}
		// Carrier oracle: accumulated counts this INSTANCE's items. Their submitTo
		// counts are given back when the flush body completes — the funnel holds the
		// flow's tag refs until the flush ctx releases, strictly after.
		var accumulated int64
		var carried []*controller // the plans below that the items went up from
		// The instance's flush deadline (zero for none), and the moment from
		// which its flush could run.
		var due, runnable time.Time
		acc := streampool.FuncAccumulator[*simValue]{
			AccumulateFn: func(ctx context.Context, v *simValue, _ error) (streampool.FlushPlan, error) {
				defer use()()
				if n := accumulating.Add(1); !cmb.Multi {
					assert.Equal(t, int32(1), n, "%v: a NewFunnel accumulates twice at once (Plan#%d)", cmb, c.Plan.ID)
				}
				defer accumulating.Add(-1)
				accumulated++
				v.accumulated = true
				if cmb.FlushDelay > 0 {
					if due.IsZero() {
						due = time.Now().Add(cmb.FlushDelay)
						runnable = due
					}
					defer func() {
						if now := time.Now(); now.After(runnable) {
							runnable = now
						}
					}()
				}
				carried = append(carried, v.carries...)
				c.assertFlowInBody(ctx, t, "accumulate body")
				err := c.executeFunc(ctx, t, cmb.Accumulate, v, nil)
				if err == nil && c.shouldReturnError(cmb.Accumulate) {
					err = ExpectedHandlerError{OpKind: opNameFunnel, OpID: cmb.ID}
				}
				if due.IsZero() {
					return streampool.FlushAtClose(), err
				}
				return streampool.FlushAt(due), err
			},
			FlushFn: func(ctx context.Context) error {
				defer use()()
				assert.Equal(t, int32(1), c.flushing.Add(1), "two flushes of a wave at once (Plan#%d)", c.Plan.ID)
				defer func() {
					c.lastFlushEnd = time.Now()
					c.flushing.Add(-1)
				}()
				if !due.IsZero() {
					if c.lastFlushEnd.After(runnable) {
						runnable = c.lastFlushEnd
					}
					late := time.Since(runnable)
					assert.LessOrEqual(t, late, maxFlushLateness,
						"%v: a flush started late (delay %v, Plan#%d)", cmb, cmb.FlushDelay, c.Plan.ID)
				}
				defer func() {
					c.carrierAdd(-accumulated)
					accumulated = 0
					for _, o := range carried {
						o.carrierAdd(-1)
					}
					carried = nil
				}()
				c.assertFlowInFlush(ctx, t, partition)
				v := &simValue{DispatchTime: time.Now()}
				err := c.executeFunc(ctx, t, cmb.Flush, v, nil)
				if err == nil && c.shouldReturnError(cmb.Flush) {
					err = ExpectedHandlerError{OpKind: opNameFunnel, OpID: cmb.ID}
				}
				return err
			},
		}
		if cmb.FlushDelay == 0 || cmb.ID%2 == 0 {
			return acc
		}
		postponed := false
		return confirmingAccumulator{acc, func(context.Context) streampool.FlushPlan {
			defer use()()
			runnable = time.Now()
			if postponed {
				return streampool.FlushPlan{}
			}
			postponed = true
			due = runnable.Add(cmb.FlushDelay)
			runnable = due
			return streampool.FlushAt(due)
		}}
	})
}

// confirmingAccumulator is an accumulator that is asked before a flush at a deadline.
type confirmingAccumulator struct {
	streampool.FuncAccumulator[*simValue]
	confirm func(ctx context.Context) streampool.FlushPlan
}

func (a confirmingAccumulator) ConfirmFlush(ctx context.Context) streampool.FlushPlan {
	return a.confirm(ctx)
}

// executeFunc walks a Func's Steps from a context where new tasks may
// be started (skim/funnel handler bodies, top-level dispatch).
// SelfTime sleeps for the drawn duration; Submit routes to the target
// sink; StartTask dispatches a runner; Subjob spawns a nested scope.
// active is the enclosing body's concurrency tracker (nil when the body
// is not limiter-bound), threaded down so Subjob steps can drop the
// body's contribution while it drives the subwave. weight is that body's
// permit weight (1 for a plain limiter or none), dropped/restored with it.
func (c *controller) executeFunc(
	ctx context.Context, t assert.TestingT, fn *Func, v *simValue, active []activeLimit,
) error {
	return c.executeFuncBody(ctx, t, fn, v, false, active)
}

// executeFuncInTask walks a Func's Steps from a task body, including StartTask
// (task-to-task scatter into the ambient wave).
func (c *controller) executeFuncInTask(
	ctx context.Context, t assert.TestingT, fn *Func, v *simValue, active []activeLimit,
) error {
	return c.executeFuncBody(ctx, t, fn, v, true, active)
}

// whileDispatching drops the body's count across one dispatch (a Submit,
// SubmitUp or StartTask step), as a Subjob step does across its drive. A
// dispatch that must wait parks the body's units and yields; the framework
// then can give those units to other work, so the body does not hold them.
// Dropping across the whole dispatch can only under-count, which keeps the
// `observed ≤ permits` assertion sound.
func whileDispatching(active []activeLimit, dispatch func()) {
	for _, a := range active {
		a.tracker.exit(a.weight)
	}
	dispatch()
	for _, a := range active {
		a.tracker.enter(a.weight)
	}
}

func (c *controller) executeFuncBody(
	ctx context.Context, t assert.TestingT, fn *Func, v *simValue, inTask bool,
	active []activeLimit,
) error {
	chk := assert.New(t)
	for _, step := range fn.Steps {
		switch s := step.(type) {
		case SelfTime:
			if err := s.wait(ctx); err != nil {
				return err
			}
		case Submit:
			if !c.rollProb(s.Prob) {
				continue
			}
			whileDispatching(active, func() {
				c.submitTo(ctx, t, s.SinkKind, s.SinkIndex, v, nil, false, inTask)
			})
		case SubmitUp:
			whileDispatching(active, func() { c.submitUp(ctx, t, s) })
		case StartTask:
			if !c.rollProb(s.Prob) {
				continue
			}
			whileDispatching(active, func() { c.startTask(ctx, t, s.RunnerIndex) })
		case Subjob:
			// Active-concurrency measurement: drop this body's
			// contribution while it drives the subwave — the span over
			// which the framework suspends the body's permit. Dropping
			// before the actual suspend and restoring after the reclaim
			// completes means both edges skew toward under-counting,
			// keeping the `observed ≤ permits` assertion sound.
			for _, a := range active {
				a.tracker.exit(a.weight)
			}
			c.runSubjob(ctx, t, s, active)
			for _, a := range active {
				a.tracker.enter(a.weight)
			}
		default:
			chk.Fail(fmt.Sprintf("unknown Step type %T", step))
		}
	}
	return nil
}

// rollProb returns true with probability p. The generator emits only
// Prob=1.0, so a threshold check suffices (no RNG).
func (c *controller) rollProb(p float64) bool {
	return p >= 1.0
}

// shouldReturnError reports whether this Func invocation should
// surface an error. The generator forces ReturnErrorProb to 0 or 1,
// so a threshold check suffices (no RNG).
func (c *controller) shouldReturnError(fn *Func) bool {
	return fn.ReturnErrorProb >= 1.0
}

// ExpectedHandlerError marks a deliberately-returned error from a
// Skimmer Handle, Funnel Accumulate, or Funnel Flush body —
// distinguished from infrastructure errors so the drain loop can
// continue past them.
type ExpectedHandlerError struct {
	OpKind string
	OpID   int
	Err    error
}

func (e ExpectedHandlerError) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("expected %s#%d error: %v", e.OpKind, e.OpID, e.Err)
	}
	return fmt.Sprintf("expected %s#%d error", e.OpKind, e.OpID)
}

func (e ExpectedHandlerError) Unwrap() error {
	return e.Err
}

// atomicMaxInt64 tracks a monotonically non-decreasing observed maximum.
type atomicMaxInt64 struct {
	value atomic.Int64
}

func (mm *atomicMaxInt64) Load() int64 {
	return mm.value.Load()
}

func (mm *atomicMaxInt64) UpdateMax(x int64) {
	for {
		old := mm.value.Load()
		if x <= old {
			return
		}
		if mm.value.CompareAndSwap(old, x) {
			return
		}
	}
}

// runScope opens the scope of a plan: with Run, or, for every third plan, with TryRun until
// it gets in, each time with twice the time to wait.
func runScope(ctx context.Context, plan *Plan, fn func(context.Context) error) error {
	if plan.ID%3 != 0 {
		return streampool.Run(ctx, fn)
	}
	for wait := time.Duration(0); ; wait = max(2*wait, 100*time.Microsecond) { //nolint:mnd // as documented
		if ran, err := streampool.TryRun(ctx, time.Now().Add(wait), fn); ran || err != nil {
			return err
		}
	}
}
