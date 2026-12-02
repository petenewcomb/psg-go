// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package sim

import (
	"fmt"
	"sort"
	"time"
)

// Plan is the static description of one Wave-equivalent unit of work.
// The runtime adapter executes a Plan against the psg API; only the
// adapter touches that API.
//
// The generator produces a layered DAG:
//
//   - Skimmers (terminal sinks) at depth 0
//   - Funnels at depths 1..MaxFunnelDepth, each Accumulate.Submit
//     wired to a shallower sink. Multiple paths may share a Funnel
//     (fan-in).
//   - Origin Launchers (one per path), Body.Submit wired to a sink
//     at depth = path-length - 1. StartTask entries for these go into
//     Plan.Steps.
//   - Fan-out Launchers dispatched from inside Skimmer.Handle and
//     Funnel.Accumulate bodies via StartTask steps
//     (scatter-from-skim/funnel, the recursive-spawn pattern).
//     Each fan-out runner Submits to a Skimmer; cycle prevention is
//     enforced by ordering (Skimmer #i's StartTasks only target
//     Skimmers with index > i).
//
// Sink-invocation bounds and path durations are computed by walking
// the DAG forward from each top-level StartTask, memoized per op.
type Plan struct {
	ID int
	// Draws is how many draws NewPlan took to find a plan within budget, and
	// Ops the plan's size (plans and operations). Set on the top plan only.
	Draws, Ops int
	// depth is the plan's subjob nesting level (0 at the top): how many
	// ancestor plans a SubmitUp may target.
	depth int
	// upwardFunnels and upwardSkimmers index the sinks that a descendant's
	// SubmitUp may target: those whose bodies cannot reach a Subjob step.
	// A target that could start a subjob would let the subjob submit up
	// into it again, and the plan would have a loop and never finish.
	upwardFunnels, upwardSkimmers []int
	// Forest marks a plan that is a forest (see forest.go): limiters and Tree
	// steps only, no operations of its own.
	Forest    bool
	PathCount int
	Steps     []Step // top-level: StartTask, possibly Subjob; Lull at a wave root; Tree in a forest
	// Pumps is how many extra goroutines share the plan's top-level steps and
	// skim its wave (pump.go); StepPump[i] names the goroutine Steps[i] runs
	// on, 0 for the plan's own. nil StepPump: all on the plan's own.
	Pumps    int
	StepPump []int
	// Procs is the top-level plan's schedule of GOMAXPROCS changes (procs.go).
	Procs           []ProcsChange
	MaxPathDuration time.Duration
	TaskLimiters    []Limiter
	FunnelLimiters  []Limiter
	Launchers       []*Launcher
	Funnels         []*Funnel
	Skimmers        []*Skimmer
	SubjobCount     int
	SubjobTaskCount int
	// Sink-invocation bounds computed at plan time. With all Probs = 1.0
	// (Deterministic mode, and what the generator emits),
	// MinSkimmerInvocations[i] == MaxSkimmerInvocations[i]; a non-unit
	// probability may drop Min to 0.
	MinSkimmerInvocations []int
	MaxSkimmerInvocations []int
	// Flow marks a plan wrapped in a streampool.WithFlow scope with a value key
	// and a tag follow-up; the controller asserts the propagation and
	// nominal-end contracts (internal/sim/flow.go). FlowSteps selects the scope
	// extent: false wraps the whole run (steps AND drain — the follow-up fires
	// inline at scope exit), true wraps ONLY the steps, so the scope exits
	// while dispatched work is still outstanding and the follow-up fires ASYNC
	// (the flowFireWork executor path) when the last carrier releases during
	// the drain — plus the carrier-counter conservation oracle.
	Flow      bool
	FlowSteps bool
	// CancelTriggerRunnerID, when >= 0, names the Launcher whose body
	// cancels this (sub)plan's wave when it runs — a plan-baked,
	// structural mid-flight cancellation. -1 means no cancellation. Only
	// set on subjob plans (see newFunc).
	CancelTriggerRunnerID int
}

// NewPlan generates a new Plan for property-based testing. A drawn plan that
// is over config.Budget is dropped and drawn again from the same stream, so a
// seed still names one plan; Plan.Draws records how many draws it took.
func NewPlan(r *Rand, config *Config) *Plan {
	for draw := 1; ; draw++ {
		if plan := drawPlan(r, config); plan != nil {
			plan.Draws = draw
			return plan
		}
		if draw == config.Budget.MaxDraws {
			panic(fmt.Sprintf("sim: no plan within budget %+v after %d draws", config.Budget, draw))
		}
	}
}

// errOverBudget stops a draw whose plan has grown past Budget.MaxOps.
type errOverBudget struct{}

// drawPlan draws one plan, or returns nil when the plan is over budget.
func drawPlan(r *Rand, config *Config) (plan *Plan) {
	defer func() {
		if rec := recover(); rec != nil {
			if _, ok := rec.(errOverBudget); !ok {
				panic(rec)
			}
			plan = nil
		}
	}()
	nextIDs := idCounters{maxOps: config.Budget.MaxOps}
	if (BiasedBoolConfig{Probability: config.Forest.Prob}).Draw(r) {
		plan = newForest(r, config, &nextIDs)
	} else {
		plan = newPlan(r, config, &nextIDs, nil)
	}
	// Drawn last, so a seed's plan is the same up to here with or without it.
	plan.Procs = drawProcs(r, &config.Procs)
	plan.Ops = nextIDs.ops()
	if !config.Budget.allows(ExpectedCost(plan)) {
		return nil
	}
	return plan
}

type idCounters struct {
	Plan        int
	TaskLimiter int
	CombLimiter int
	Launcher    int
	Funnel      int
	Skimmer     int
	// maxOps bounds the plan's size during generation (Budget.MaxOps); 0 is
	// no bound.
	maxOps int
}

// ops counts the plans and operations generated so far.
func (n *idCounters) ops() int { return n.Plan + n.Launcher + n.Funnel + n.Skimmer }

// grew checks the size bound after one more plan or operation.
func (n *idCounters) grew() {
	if n.maxOps > 0 && n.ops() > n.maxOps {
		panic(errOverBudget{})
	}
}

// The generator is dense by nature; refactoring into helpers obscures
// the path-construction flow.
//
// parentPlan is non-nil when generating a nested (subjob) Plan; it
// enables cross-subjob limiter inheritance (see Limiter.InheritFromParent).
//
// drawWeight picks a launcher's per-dispatch permit weight: a value in
// [1, permits] when bound to a weighted task limiter (exercising w>=2
// acquisition), else 1. The clamp to permits keeps the demand feasible — the
// sim exercises the weighted acquire/gather path, not the oversized-refuse one
// (that is covered by the weighted limiter's unit tests).
func drawWeight(r *Rand, lim Limiter, name string) int {
	if !lim.Weighted {
		return 1
	}
	return r.IntRange(1, lim.Permits)
}

// drawLimiterBinding samples a runner's task-limiter binding: a small deduped subset
// (1-2) of the count limiters, ascending, each with its per-limiter weight. Binding more
// than one exercises joint AND-composition. Distinct indexes are drawn without rejection
// (the second maps around the first) so the draw count stays deterministic.
func drawLimiterBinding(r *Rand, limiters []Limiter, count int, name string) (idxs, weights []int) {
	if count == 0 {
		return nil, nil
	}
	const maxBindings = 2
	n := r.IntRange(1, min(maxBindings, count))
	i0 := r.IntRange(0, count-1)
	idxs = append(idxs, i0)
	if n == maxBindings {
		// count-1 choices remain once i0 is excluded (j maps around i0 below).
		j := r.IntRange(0, count-maxBindings)
		if j >= i0 {
			j++ // skip i0 so the two are distinct
		}
		// Two DISTINCT sim indexes can still alias the SAME streampool Pool through
		// inheritance — including transitively, when two chains reach one ancestor
		// limiter via different intermediate indexes — and binding one op to the same
		// Pool twice would panic (the binding set's duplicate check). An inherited entry
		// mirrors its ancestor's ID (genLimiter), so equal IDs ⟺ same Pool; drop the
		// second in that case.
		alias := limiters[i0].ID == limiters[j].ID
		if !alias {
			if j < i0 {
				idxs = []int{j, i0} // keep ascending
			} else {
				idxs = append(idxs, j)
			}
		}
	}
	for _, idx := range idxs {
		weights = append(weights, drawWeight(r, limiters[idx], fmt.Sprintf("%s.Limiter%d", name, idx)))
	}
	return idxs, weights
}

// drawPlainLimiterBinding is drawLimiterBinding restricted to the plain members
// of limiters, for a flush (which has nothing to weigh). Returns indexes into
// limiters; nil when no plain member exists.
func drawPlainLimiterBinding(r *Rand, limiters []Limiter, name string) []int {
	var plainIdxs []int
	var plain []Limiter
	for i, lim := range limiters {
		if !lim.Weighted {
			plainIdxs = append(plainIdxs, i)
			plain = append(plain, lim)
		}
	}
	idxs, _ := drawLimiterBinding(r, plain, len(plain), name)
	for k, i := range idxs {
		idxs[k] = plainIdxs[i]
	}
	return idxs
}

// drawLimiters draws plan's task and funnel limiters. parentPlan is the
// enclosing plan whose same-kind limiters a draw may alias (a subjob's
// parent, a tree's forest); nil at the top.
func drawLimiters(r *Rand, config *Config, nextIDs *idCounters, parentPlan, plan *Plan) {
	// genLimiter draws one limiter, possibly aliasing a same-kind limiter of
	// parentPlan.
	genLimiter := func(
		kind string, i int, cfg *LimiterConfig, parentLimiters []Limiter, nextID *int,
	) Limiter {
		if parentPlan != nil && len(parentLimiters) > 0 &&
			cfg.Inherit.Draw(r) {
			k := r.IntRange(0, len(parentLimiters)-1)
			parent := parentLimiters[k]
			return Limiter{ID: parent.ID, Permits: parent.Permits, Weighted: parent.Weighted, InheritFromParent: k}
		}
		id := *nextID
		*nextID++
		permits := cfg.Permits.Draw(r)
		// Weighted only when permits >= 2 (a weight-1-only ceiling is plain
		// by another name).
		const minWeightedPermits = 2
		weighted := permits >= minWeightedPermits &&
			cfg.Weighted.Draw(r)
		return Limiter{
			ID:                id,
			Permits:           permits,
			Weighted:          weighted,
			InheritFromParent: -1,
		}
	}
	var parentTaskLimiters, parentFunnelLimiters []Limiter
	if parentPlan != nil {
		parentTaskLimiters = parentPlan.TaskLimiters
		parentFunnelLimiters = parentPlan.FunnelLimiters
	}
	taskLimiterCount := config.TaskLimiter.Count.Draw(r)
	plan.TaskLimiters = make([]Limiter, taskLimiterCount)
	for i := range plan.TaskLimiters {
		plan.TaskLimiters[i] = genLimiter("Task", i, &config.TaskLimiter, parentTaskLimiters, &nextIDs.TaskLimiter)
	}
	combLimiterCount := config.FunnelLimiter.Count.Draw(r)
	plan.FunnelLimiters = make([]Limiter, combLimiterCount)
	for i := range plan.FunnelLimiters {
		plan.FunnelLimiters[i] = genLimiter("Funnel", i, &config.FunnelLimiter, parentFunnelLimiters, &nextIDs.CombLimiter)
	}
}

//nolint:gocognit,funlen // see above
func newPlan(r *Rand, config *Config, nextIDs *idCounters, parentPlan *Plan) *Plan {
	planID := nextIDs.Plan
	nextIDs.Plan++
	nextIDs.grew()
	plan := &Plan{ID: planID, CancelTriggerRunnerID: -1}
	if parentPlan != nil {
		plan.depth = parentPlan.depth + 1
	}
	plan.Flow = (BiasedBoolConfig{Probability: config.Flow.ScopeProb}).Draw(r)
	if plan.Flow {
		plan.FlowSteps = (BiasedBoolConfig{Probability: config.Flow.StepsOnlyProb}).Draw(r)
	}

	nextIDsOrigin := *nextIDs

	drawLimiters(r, config, nextIDs, parentPlan, plan)
	taskLimiterCount := len(plan.TaskLimiters)
	combLimiterCount := len(plan.FunnelLimiters)

	// === Skimmers, layered by depth across [0, MaxDepth]. Skimmers
	// at depth == MaxDepth are terminal (no StartTasks); shallower ones
	// can scatter to strictly-deeper Skimmers. Multiple Skimmers may
	// share a depth (including multiple terminals). ===
	maxSkimmerDepth := config.Skimmer.MaxDepth
	if maxSkimmerDepth < 0 {
		maxSkimmerDepth = 0
	}
	skimmerCount := config.Skimmer.Count.Draw(r)
	plan.Skimmers = make([]*Skimmer, skimmerCount)
	for i := range plan.Skimmers {
		id := nextIDs.Skimmer
		nextIDs.Skimmer++
		nextIDs.grew()
		depth := 0
		if maxSkimmerDepth > 0 {
			depth = r.IntRange(0, maxSkimmerDepth)
		}
		plan.Skimmers[i] = &Skimmer{
			ID:    id,
			Depth: depth,
			Handle: newFunc(r, plan, config, &config.Skimmer.Handle, nextIDs,
				fmt.Sprintf("Skimmer#%d.Handle", id), true), // skim handlers may drive subwaves
		}
		// A gated skimmer binds TASK limiters, so its handler and the launchers
		// feeding it share a pool by construction.
		if taskLimiterCount > 0 && config.Skimmer.LimiterBind.Draw(r) {
			plan.Skimmers[i].LimiterIndexes, plan.Skimmers[i].LimiterWeights = drawLimiterBinding(
				r, plan.TaskLimiters, taskLimiterCount, fmt.Sprintf("Skimmer#%d", id))
		}
	}
	// Sort Skimmers by depth ascending — needed so cascade-target
	// lookups can iterate forward when wiring StartTasks below.
	sort.SliceStable(plan.Skimmers, func(i, j int) bool {
		return plan.Skimmers[i].Depth < plan.Skimmers[j].Depth
	})
	// Ensure at least one Skimmer is at MaxDepth (terminal). If the
	// random draw didn't produce one, snap the last Skimmer to MaxDepth.
	if maxSkimmerDepth > 0 && len(plan.Skimmers) > 0 &&
		plan.Skimmers[len(plan.Skimmers)-1].Depth < maxSkimmerDepth {
		plan.Skimmers[len(plan.Skimmers)-1].Depth = maxSkimmerDepth
	}

	// === Funnels (depth 1..maxFunnelDepth, shared across paths for fan-in) ===
	maxFunnelDepth := config.Path.Length.Max - 1
	if maxFunnelDepth < 1 {
		maxFunnelDepth = 1
	}
	funnelCount := config.Funnel.Count.Draw(r)
	plan.Funnels = make([]*Funnel, funnelCount)
	for i := range plan.Funnels {
		id := nextIDs.Funnel
		nextIDs.Funnel++
		nextIDs.grew()
		depth := r.IntRange(1, maxFunnelDepth)
		plan.Funnels[i] = &Funnel{
			ID:    id,
			Depth: depth,
			Accumulate: newFunc(r, plan, config, &config.Funnel.Accumulate, nextIDs,
				fmt.Sprintf("Funnel#%d.Accumulate", id), true),
			Flush: newFunc(r, plan, config, &config.Funnel.Flush, nextIDs,
				fmt.Sprintf("Funnel#%d.Flush", id), true),
		}
		if combLimiterCount > 0 {
			name := fmt.Sprintf("Funnel#%d", id)
			plan.Funnels[i].LimiterIndexes, plan.Funnels[i].LimiterWeights = drawLimiterBinding(
				r, plan.FunnelLimiters, combLimiterCount, name)
			if config.Funnel.FlushLimiterBind.Draw(r) {
				plan.Funnels[i].FlushLimiterIndexes = drawPlainLimiterBinding(r, plan.FunnelLimiters, name+".Flush")
			}
		}
	}
	// Sort by depth ascending so earlier-indexed Funnels are shallower —
	// enables the wiring loop below to pick downstream candidates by index.
	sort.SliceStable(plan.Funnels, func(i, j int) bool {
		return plan.Funnels[i].Depth < plan.Funnels[j].Depth
	})

	// Wire each Funnel.Accumulate.Submit to a shallower sink
	// (Skimmer or Funnel with strictly smaller Depth).
	type sinkRef struct {
		kind SinkKind
		idx  int
	}
	for i, c := range plan.Funnels {
		var sinks []sinkRef
		for gi := range plan.Skimmers {
			sinks = append(sinks, sinkRef{SinkSkimmer, gi})
		}
		for ci := 0; ci < i; ci++ {
			if plan.Funnels[ci].Depth < c.Depth {
				sinks = append(sinks, sinkRef{SinkFunnel, ci})
			}
		}
		pick := r.IntRange(0, len(sinks)-1)
		c.Accumulate.Steps = append(c.Accumulate.Steps, Submit{
			Prob:      probValue(config, 1.0),
			SinkKind:  sinks[pick].kind,
			SinkIndex: sinks[pick].idx,
		})
	}

	// === Scatter-from-skim and scatter-from-funnel. ===
	//
	// Non-terminal Skimmers (depth < MaxDepth) dispatch fan-out
	// runners targeting Skimmers at strictly greater depth — this
	// gives multi-hop Skimmer chains while keeping the cascade
	// bounded by MaxDepth. Funnels dispatch fan-out runners
	// targeting any Skimmer.
	// Fan-out runners have intentionally simple bodies: SelfTime
	// drawn from Launcher.Body config, plus the destination Submit.
	// No Subjob — Subjobs in fan-outs compound the cascade
	// catastrophically (each Skimmer-cascade level multiplies, and
	// adding Subjob recursion on top is too much). Origin Launchers
	// (paths) still get Subjob via newFunc.
	addFanoutRunner := func(targetSkimmerIdx int, name string) int {
		id := nextIDs.Launcher
		nextIDs.Launcher++
		nextIDs.grew()
		body := &Func{}
		errCfg := BiasedBoolConfig{Probability: config.Launcher.Body.ReturnErrorProb}
		if errCfg.Draw(r) {
			body.ReturnErrorProb = 1
		}
		body.Steps = append(body.Steps, drawSelfTimes(r, config, &config.Launcher.Body.SelfTime, name)...)
		body.Steps = append(body.Steps,
			Submit{
				Prob:      probValue(config, 1.0),
				SinkKind:  SinkSkimmer,
				SinkIndex: targetSkimmerIdx,
			},
		)
		runner := &Launcher{
			ID:    id,
			Depth: 1,
			Body:  body,
		}
		if taskLimiterCount > 0 {
			runner.LimiterIndexes, runner.LimiterWeights = drawLimiterBinding(r, plan.TaskLimiters, taskLimiterCount, name)
		}
		plan.Launchers = append(plan.Launchers, runner)
		return len(plan.Launchers) - 1
	}
	for gIdx, g := range plan.Skimmers {
		if g.Depth >= maxSkimmerDepth {
			continue // terminal — no StartTasks
		}
		// Candidate targets: Skimmers at strictly greater depth.
		var candidates []int
		for tIdx, t := range plan.Skimmers {
			if t.Depth > g.Depth {
				candidates = append(candidates, tIdx)
			}
		}
		if len(candidates) == 0 {
			continue
		}
		sc := config.Skimmer.ScatterCount.Draw(r)
		for s := 0; s < sc; s++ {
			pick := r.IntRange(0, len(candidates)-1)
			runnerIdx := addFanoutRunner(candidates[pick],
				fmt.Sprintf("FanoutRunner.from-Skimmer#%d[%d]", g.ID, s))
			g.Handle.Steps = append(g.Handle.Steps, StartTask{
				Prob:        probValue(config, 1.0),
				RunnerIndex: runnerIdx,
			})
		}
		_ = gIdx
	}
	for _, c := range plan.Funnels {
		if len(plan.Skimmers) == 0 {
			continue
		}
		sc := config.Funnel.ScatterCount.Draw(r)
		for s := 0; s < sc; s++ {
			targetIdx := r.IntRange(0, len(plan.Skimmers)-1)
			runnerIdx := addFanoutRunner(targetIdx,
				fmt.Sprintf("FanoutRunner.from-Funnel#%d[%d]", c.ID, s))
			c.Accumulate.Steps = append(c.Accumulate.Steps, StartTask{
				Prob:        probValue(config, 1.0),
				RunnerIndex: runnerIdx,
			})
		}
	}

	// === Origin Launchers (one per path). Each path's Body.Submit
	// targets a sink at depth = pathLength - 1. Multiple paths may
	// share the same target — that's fan-in. ===
	plan.PathCount = config.Path.Count.Draw(r)
	for i := 0; i < plan.PathCount; i++ {
		length := config.Path.Length.Draw(r)

		var pickedSinkKind SinkKind
		var pickedSinkIdx int
		if length == 1 {
			pickedSinkKind = SinkSkimmer
			pickedSinkIdx = r.IntRange(0, len(plan.Skimmers)-1)
		} else {
			// Try to find a Funnel exactly at depth length-1
			var candidates []int
			for ci, c := range plan.Funnels {
				if c.Depth == length-1 {
					candidates = append(candidates, ci)
				}
			}
			switch {
			case len(candidates) > 0:
				pickedSinkKind = SinkFunnel
				pickedSinkIdx = candidates[r.IntRange(0, len(candidates)-1)]
			case len(plan.Funnels) > 0:
				// Fallback: any Funnel
				pickedSinkKind = SinkFunnel
				pickedSinkIdx = r.IntRange(0, len(plan.Funnels)-1)
			default:
				// No Funnels — target a Skimmer
				pickedSinkKind = SinkSkimmer
				pickedSinkIdx = r.IntRange(0, len(plan.Skimmers)-1)
			}
		}

		id := nextIDs.Launcher
		nextIDs.Launcher++
		nextIDs.grew()
		runner := &Launcher{
			ID:    id,
			Depth: length,
			Body: newFunc(r, plan, config, &config.Launcher.Body, nextIDs,
				fmt.Sprintf("Launcher#%d.Body", id), true),
		}
		if taskLimiterCount > 0 {
			runner.LimiterIndexes, runner.LimiterWeights = drawLimiterBinding(
				r, plan.TaskLimiters, taskLimiterCount, fmt.Sprintf("Launcher#%d", id))
		}
		// Task-to-task scatter: dispatch terminal fan-out tasks into the same wave
		// (cycle-free — targets are Submit-only leaves). Sharing a task limiter with
		// this launcher exercises the self-acquisition shape.
		if len(plan.Skimmers) > 0 {
			tsc := config.Launcher.ScatterCount.Draw(r)
			for s := 0; s < tsc; s++ {
				targetIdx := r.IntRange(0, len(plan.Skimmers)-1)
				runnerIdx := addFanoutRunner(targetIdx,
					fmt.Sprintf("TaskScatterRunner.from-Launcher#%d[%d]", id, s))
				runner.Body.Steps = append(runner.Body.Steps, StartTask{
					Prob:        probValue(config, 1.0),
					RunnerIndex: runnerIdx,
				})
			}
		}
		runner.Body.Steps = append(runner.Body.Steps, Submit{
			Prob:      probValue(config, 1.0),
			SinkKind:  pickedSinkKind,
			SinkIndex: pickedSinkIdx,
		})
		plan.Launchers = append(plan.Launchers, runner)
		plan.Steps = append(plan.Steps, StartTask{
			Prob:        probValue(config, 1.0),
			RunnerIndex: len(plan.Launchers) - 1,
		})
	}
	if parentPlan == nil || parentPlan.Forest {
		plan.Steps = append(plan.Steps, drawLulls(r, &config.Lull)...)
	}
	Permute(r, plan.Steps)
	drawPumps(r, &config.Pump, plan)

	// === Compute sink-invocation bounds and path durations via DAG walk. ===
	plan.MinSkimmerInvocations = make([]int, len(plan.Skimmers))
	plan.MaxSkimmerInvocations = make([]int, len(plan.Skimmers))
	contribCache := map[any]map[int]int{}
	skimmerIdx := map[*Skimmer]int{}
	for gi, g := range plan.Skimmers {
		skimmerIdx[g] = gi
	}
	var contribOf func(op any) map[int]int
	contribOf = func(op any) map[int]int {
		if c, ok := contribCache[op]; ok {
			return c
		}
		contrib := map[int]int{}
		var body *Func
		switch o := op.(type) {
		case *Launcher:
			body = o.Body
		case *Funnel:
			body = o.Accumulate
		case *Skimmer:
			body = o.Handle
			contrib[skimmerIdx[o]] = 1
		}
		if body != nil {
			for _, step := range body.Steps {
				switch s := step.(type) {
				case Submit:
					var target any
					switch s.SinkKind {
					case SinkSkimmer:
						target = plan.Skimmers[s.SinkIndex]
					case SinkFunnel:
						target = plan.Funnels[s.SinkIndex]
					}
					for gi, cnt := range contribOf(target) {
						contrib[gi] += cnt
					}
				case StartTask:
					for gi, cnt := range contribOf(plan.Launchers[s.RunnerIndex]) {
						contrib[gi] += cnt
					}
				}
			}
		}
		contribCache[op] = contrib
		return contrib
	}
	for _, step := range plan.Steps {
		st, ok := step.(StartTask)
		if !ok {
			continue
		}
		for gi, cnt := range contribOf(plan.Launchers[st.RunnerIndex]) {
			plan.MinSkimmerInvocations[gi] += cnt
			plan.MaxSkimmerInvocations[gi] += cnt
		}
	}

	plan.MaxPathDuration = computeMaxPathDuration(plan)
	computeUpwardTargets(plan)
	plan.SubjobCount = nextIDs.Plan - nextIDsOrigin.Plan

	return plan
}

// probValue returns 1.0 in Deterministic mode, else the given prob.
func probValue(config *Config, p float64) float64 {
	if config.Deterministic {
		return 1.0
	}
	return p
}

// newFunc constructs a Func with a SelfTime step (always present) and
// optional Subjob step (probabilistically). ReturnErrorProb is resolved
// to a deterministic 0 or 1 at plan-construction time via a Bernoulli
// draw against funcConfig.ReturnErrorProb. Submits and StartTasks are appended by
// the caller based on path-construction context.
// allowSubjob lets the body draw a Subjob step.
func newFunc(
	r *Rand, plan *Plan, config *Config, funcConfig *FuncConfig, nextIDs *idCounters, name string,
	allowSubjob bool,
) *Func {
	fn := &Func{}
	errCfg := BiasedBoolConfig{Probability: funcConfig.ReturnErrorProb}
	if errCfg.Draw(r) {
		fn.ReturnErrorProb = 1
	} else {
		fn.ReturnErrorProb = 0
	}
	fn.Steps = append(fn.Steps, drawSelfTimes(r, config, &funcConfig.SelfTime, name)...)

	if allowSubjob && config.Subjob.MaxDepth > 0 && funcConfig.Subjob.Add.Draw(r) {
		subConfig := *config
		subConfig.Subjob.MaxDepth--
		const subjobPathShrinkDivisor = 2
		subConfig.Path.Length.Med = max(subConfig.Path.Length.Min, subConfig.Path.Length.Med/subjobPathShrinkDivisor)
		if div := config.Subjob.PathCountShrinkDivisor; div > 1 {
			subConfig.Path.Count.Med = max(subConfig.Path.Count.Min, subConfig.Path.Count.Med/div)
			subConfig.Path.Count.Max = max(subConfig.Path.Count.Min, subConfig.Path.Count.Max/div)
		}
		subPlan := newPlan(r, &subConfig, nextIDs, plan)
		// Bake a mid-flight cancellation into some subjobs: a designated
		// launcher's body cancels the subwave when it runs (structural,
		// plan-baked trigger; only the interleaving that decides what is
		// blocked at cancel time is nondeterministic). Exercises the
		// cancellation/teardown error paths. The disrupted ops may not reach
		// their sinks, so the subplan's skimmer lower bounds drop to zero.
		if len(subPlan.Launchers) > 0 &&
			(BiasedBoolConfig{Probability: config.Subjob.CancelProb}).Draw(r) {
			k := r.IntRange(0, len(subPlan.Launchers)-1)
			subPlan.CancelTriggerRunnerID = subPlan.Launchers[k].ID
			for i := range subPlan.MinSkimmerInvocations {
				subPlan.MinSkimmerInvocations[i] = 0
			}
		}
		plan.SubjobTaskCount += len(subPlan.Launchers) + subPlan.SubjobTaskCount
		fn.Steps = append(fn.Steps, Subjob{Prob: probValue(config, 1.0), Plan: subPlan})
	}
	if plan.depth > 0 && (BiasedBoolConfig{Probability: config.Subjob.UpwardSubmitProb}).Draw(r) {
		kind := SinkSkimmer
		if r.IntRange(0, 1) == 1 {
			kind = SinkFunnel
		}
		const maxPick = 1 << 20
		fn.Steps = append(fn.Steps, SubmitUp{
			Levels: r.IntRange(1, upwardMaxLevels(config, plan.depth)),
			Kind:   kind,
			Pick:   r.IntRange(0, maxPick),
		})
	}
	return fn
}

// computeMaxPathDuration returns the longest causal-time chain through
// the plan's DAG starting from any top-level StartTask. Bodies execute
// sequentially within their own scope; downstream sinks process in
// parallel (so max across downstream chains, not sum).
func computeMaxPathDuration(plan *Plan) time.Duration {
	cache := map[any]time.Duration{}
	var durationFromOp func(op any) time.Duration
	durationFromOp = func(op any) time.Duration {
		if d, ok := cache[op]; ok {
			return d
		}
		var body *Func
		switch o := op.(type) {
		case *Launcher:
			body = o.Body
		case *Funnel:
			body = o.Accumulate
		case *Skimmer:
			body = o.Handle
		}
		var bodyDur time.Duration
		var maxDownstream time.Duration
		if body != nil {
			for _, step := range body.Steps {
				bodyDur += step.Duration()
				switch s := step.(type) {
				case Submit:
					var target any
					switch s.SinkKind {
					case SinkSkimmer:
						target = plan.Skimmers[s.SinkIndex]
					case SinkFunnel:
						target = plan.Funnels[s.SinkIndex]
					}
					if d := durationFromOp(target); d > maxDownstream {
						maxDownstream = d
					}
				case StartTask:
					if d := durationFromOp(plan.Launchers[s.RunnerIndex]); d > maxDownstream {
						maxDownstream = d
					}
				}
			}
		}
		total := bodyDur + maxDownstream
		cache[op] = total
		// Memoize on the op struct's pathDuration field for Dump output.
		switch o := op.(type) {
		case *Launcher:
			o.pathDuration = total
		case *Funnel:
			o.pathDuration = total
		case *Skimmer:
			o.pathDuration = total
		}
		return total
	}

	var maxPath time.Duration
	for _, step := range plan.Steps {
		if st, ok := step.(StartTask); ok {
			if d := durationFromOp(plan.Launchers[st.RunnerIndex]); d > maxPath {
				maxPath = d
			}
		}
	}
	return maxPath
}

// computeUpwardTargets fills plan.upwardFunnels and plan.upwardSkimmers. It
// follows each sink's bodies (accumulate and flush for a funnel, the handler
// for a skimmer), their Submit steps into the plan's sinks and their StartTask
// steps into the plan's launchers. A sink is a target only if no body reached
// that way has a Subjob step.
func computeUpwardTargets(plan *Plan) {
	reaches := map[any]bool{}
	var reachesSubjob func(op any) bool
	reachesSubjob = func(op any) bool {
		if r, ok := reaches[op]; ok {
			return r
		}
		reaches[op] = false // the plan graph has no loops; this only memoizes
		var bodies []*Func
		switch o := op.(type) {
		case *Launcher:
			bodies = []*Func{o.Body}
		case *Funnel:
			bodies = []*Func{o.Accumulate, o.Flush}
		case *Skimmer:
			bodies = []*Func{o.Handle}
		}
		r := false
		for _, body := range bodies {
			if body == nil {
				continue
			}
			for _, step := range body.Steps {
				switch s := step.(type) {
				case Subjob:
					r = true
				case Submit:
					if s.SinkKind == SinkSkimmer {
						r = r || reachesSubjob(plan.Skimmers[s.SinkIndex])
					} else {
						r = r || reachesSubjob(plan.Funnels[s.SinkIndex])
					}
				case StartTask:
					r = r || reachesSubjob(plan.Launchers[s.RunnerIndex])
				}
			}
		}
		reaches[op] = r
		return r
	}
	for i, f := range plan.Funnels {
		if !reachesSubjob(f) {
			plan.upwardFunnels = append(plan.upwardFunnels, i)
		}
	}
	for i, sk := range plan.Skimmers {
		if !reachesSubjob(sk) {
			plan.upwardSkimmers = append(plan.upwardSkimmers, i)
		}
	}
}

// Format implements fmt.Formatter for pretty-printing a plan.
func (p *Plan) Format(f fmt.State, verb rune) {
	if verb != 'v' {
		panic("unsupported verb")
	}
	if f.Flag('#') {
		p.Dump(f, "")
	} else {
		_, _ = fmt.Fprintf(f, "Plan#%d", p.ID)
	}
}

func (p *Plan) Dump(fs fmt.State, indent string) {
	name := fmt.Sprint(p)
	if p.Forest {
		_, _ = fmt.Fprintf(fs, "%s: forest of %d trees", name, len(p.Steps))
	} else {
		_, _ = fmt.Fprintf(fs, "%s: pathCount=%d maxPathDuration=%v",
			name, p.PathCount, p.MaxPathDuration)
	}
	if p.Pumps > 0 {
		_, _ = fmt.Fprintf(fs, " pumps=%d", p.Pumps)
	}
	if len(p.Procs) > 0 {
		_, _ = fmt.Fprintf(fs, " procs=%v", p.Procs)
	}
	for i := range p.TaskLimiters {
		_, _ = fmt.Fprintf(fs, "\n%s   TaskLimiters[%d]: %#v", indent, i, &p.TaskLimiters[i])
	}
	for i := range p.FunnelLimiters {
		_, _ = fmt.Fprintf(fs, "\n%s   FunnelLimiters[%d]: %#v", indent, i, &p.FunnelLimiters[i])
	}
	for i, r := range p.Launchers {
		_, _ = fmt.Fprintf(fs, "\n%s   Launchers[%d]: ", indent, i)
		r.Dump(fs, indent+"     ")
	}
	for i, c := range p.Funnels {
		_, _ = fmt.Fprintf(fs, "\n%s   Funnels[%d]: ", indent, i)
		c.Dump(fs, indent+"     ")
	}
	for i, g := range p.Skimmers {
		_, _ = fmt.Fprintf(fs, "\n%s   Skimmers[%d]: ", indent, i)
		g.Dump(fs, indent+"     ")
	}
	var t time.Duration
	for i, s := range p.Steps {
		_, _ = fmt.Fprintf(fs, "\n%s%s step %d/%d (+%v): ", indent, name, i+1, len(p.Steps)+1, t)
		if pump := p.stepPump(i); pump > 0 {
			_, _ = fmt.Fprintf(fs, "on pump %d: ", pump)
		}
		s.Dump(fs, indent)
		t += s.Duration()
	}
	_, _ = fmt.Fprintf(fs, "\n%s%s step %d/%d (+%v): ends at %v",
		indent, name, len(p.Steps)+1, len(p.Steps)+1, t, p.MaxPathDuration)
}

// upwardMaxLevels is the largest SubmitUp.Levels for a plan at depth.
func upwardMaxLevels(config *Config, depth int) int {
	if m := config.Subjob.UpwardMaxLevels; m > 0 && m < depth {
		return m
	}
	return depth
}
