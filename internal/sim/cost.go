// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package sim

import (
	"fmt"
	"time"
)

// PlanCost is the expected work of one run of a plan, over the plan and every
// subjob plan it reaches. A Subjob step runs its whole plan each time its body
// runs, so subjob cost multiplies through the levels. A flush is counted once
// per accumulate, which is an upper bound. A SubmitUp step costs the ancestor
// operation it reaches.
// Steps follow rollProb: a step runs only when its Prob is at least 1.
type PlanCost struct {
	// BodyRuns counts launcher bodies, accumulates, flushes and skim handlers.
	BodyRuns float64
	// BodyTime is the sum of their SelfTime steps, and SpinTime the part of
	// it that spins (SelfTimeSpin): the only kind that needs a processor.
	BodyTime, SpinTime time.Duration
	// CriticalPath is the plan's longest causal chain (MaxPathDuration; for a
	// forest, the longest over its trees).
	CriticalPath time.Duration
	// LullFloor is the top-level lulls' wait: each pump runs its lulls in
	// sequence, so the floor is the largest sum over the pumps. For a forest
	// it is the largest over its trees. Taking the largest is not exact (a
	// tree's lulls and another tree's path overlap), but it is close.
	LullFloor time.Duration
	// The limiter bound: the largest, over limiters, of the work bound to the
	// limiter (times the binding's weight) divided by its permits. A run
	// cannot take less than this, whatever the worker count. Runs and time
	// are taken separately; they can name different limiters.
	LimiterBoundRuns float64
	LimiterBoundTime time.Duration
}

func (c PlanCost) String() string {
	return fmt.Sprintf("bodyRuns=%.0f bodyTime=%v spinTime=%v criticalPath=%v lullFloor=%v "+
		"limiterBound={runs %.0f, time %v}",
		c.BodyRuns, c.BodyTime, c.SpinTime, c.CriticalPath, c.LullFloor, c.LimiterBoundRuns, c.LimiterBoundTime)
}

// ExpectedCost returns the expected cost of one run of plan.
func ExpectedCost(plan *Plan) PlanCost {
	w := costWalk{memo: map[any]*costVec{}, parent: map[*Plan]*Plan{}}
	v := w.plan(plan)
	c := PlanCost{
		BodyRuns:     v.runs,
		BodyTime:     time.Duration(v.time),
		SpinTime:     time.Duration(v.spin),
		CriticalPath: plan.MaxPathDuration,
		LullFloor:    lullFloor(plan),
	}
	// A forest's trees run concurrently, each with its own lulls.
	for _, step := range plan.Steps {
		if tr, ok := step.(Tree); ok {
			c.CriticalPath = max(c.CriticalPath, tr.Plan.MaxPathDuration)
			c.LullFloor = max(c.LullFloor, lullFloor(tr.Plan))
		}
	}
	for k, l := range v.load {
		permits := float64(w.limiter(k).Permits)
		c.LimiterBoundRuns = max(c.LimiterBoundRuns, l.runs/permits)
		c.LimiterBoundTime = max(c.LimiterBoundTime, time.Duration(l.time/permits))
	}
	return c
}

// limKey names a limiter by the plan that owns it: an inherited entry
// resolves to its parent's entry.
type limKey struct {
	plan   *Plan
	funnel bool
	idx    int
}

type limLoad struct{ runs, time float64 }

type costVec struct {
	runs, time, spin float64
	load             map[limKey]limLoad
}

func newVec() *costVec { return &costVec{load: map[limKey]limLoad{}} }

func (v *costVec) add(o *costVec) {
	v.runs += o.runs
	v.time += o.time
	v.spin += o.spin
	for k, l := range o.load {
		cur := v.load[k]
		v.load[k] = limLoad{cur.runs + l.runs, cur.time + l.time}
	}
}

type costWalk struct {
	memo   map[any]*costVec
	parent map[*Plan]*Plan
}

func (w *costWalk) limiter(k limKey) Limiter {
	if k.funnel {
		return k.plan.FunnelLimiters[k.idx]
	}
	return k.plan.TaskLimiters[k.idx]
}

func (w *costWalk) resolve(plan *Plan, funnel bool, idx int) limKey {
	k := limKey{plan, funnel, idx}
	for {
		inh := w.limiter(k).InheritFromParent
		p := w.parent[k.plan]
		if inh < 0 || p == nil {
			return k
		}
		k = limKey{p, funnel, inh}
	}
}

func (w *costWalk) plan(plan *Plan) *costVec {
	if v, ok := w.memo[plan]; ok {
		return v
	}
	v := newVec()
	for _, step := range plan.Steps {
		v.add(w.step(plan, step))
	}
	w.memo[plan] = v
	return v
}

func (w *costWalk) step(plan *Plan, step Step) *costVec {
	switch s := step.(type) {
	case StartTask:
		if s.Prob >= 1 {
			return w.op(plan, plan.Launchers[s.RunnerIndex])
		}
	case Submit:
		if s.Prob >= 1 {
			if s.SinkKind == SinkSkimmer {
				return w.op(plan, plan.Skimmers[s.SinkIndex])
			}
			return w.op(plan, plan.Funnels[s.SinkIndex])
		}
	case Subjob:
		if s.Prob >= 1 {
			w.parent[s.Plan] = plan
			return w.plan(s.Plan)
		}
	case Tree:
		w.parent[s.Plan] = plan
		return w.plan(s.Plan)
	case SubmitUp:
		tp := plan
		for i := 0; i < s.Levels && tp != nil; i++ {
			tp = w.parent[tp]
		}
		if tp == nil {
			break
		}
		kind := s.Kind
		targets := func(k SinkKind) []int {
			if k == SinkFunnel {
				return tp.upwardFunnels
			}
			return tp.upwardSkimmers
		}
		if len(targets(kind)) == 0 {
			kind = SinkFunnel + SinkSkimmer - kind
		}
		ts := targets(kind)
		if len(ts) == 0 {
			break
		}
		if kind == SinkSkimmer {
			return w.op(tp, tp.Skimmers[ts[s.Pick%len(ts)]])
		}
		return w.op(tp, tp.Funnels[ts[s.Pick%len(ts)]])
	}
	return newVec()
}

// op is the expected cost caused by one item or task reaching op, its own
// body runs included.
func (w *costWalk) op(plan *Plan, op any) *costVec {
	if v, ok := w.memo[op]; ok {
		return v
	}
	v := newVec()
	body := func(fn *Func, funnel bool, idxs, weights []int) {
		if fn == nil {
			return
		}
		var t float64
		for _, step := range fn.Steps {
			if st, ok := step.(SelfTime); ok {
				t += float64(st.Duration())
				if st.Kind == SelfTimeSpin {
					v.spin += float64(st.Duration())
				}
			}
		}
		v.runs++
		v.time += t
		for i, idx := range idxs {
			wt := 1.0
			if i < len(weights) {
				wt = float64(weights[i])
			}
			k := w.resolve(plan, funnel, idx)
			cur := v.load[k]
			v.load[k] = limLoad{cur.runs + wt, cur.time + wt*t}
		}
		for _, step := range fn.Steps {
			v.add(w.step(plan, step))
		}
	}
	switch o := op.(type) {
	case *Launcher:
		body(o.Body, false, o.LimiterIndexes, o.LimiterWeights)
	case *Skimmer:
		body(o.Handle, false, o.LimiterIndexes, o.LimiterWeights)
	case *Funnel:
		body(o.Accumulate, true, o.LimiterIndexes, o.LimiterWeights)
		body(o.Flush, true, o.FlushLimiterIndexes, nil)
	}
	w.memo[op] = v
	return v
}

func lullFloor(plan *Plan) time.Duration {
	perPump := map[int]time.Duration{}
	var floor time.Duration
	for i, step := range plan.Steps {
		if l, ok := step.(Lull); ok {
			p := plan.stepPump(i)
			perPump[p] += l.Wait
			floor = max(floor, perPump[p])
		}
	}
	return floor
}
