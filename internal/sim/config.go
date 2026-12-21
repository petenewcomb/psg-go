// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package sim

import "time"

//nolint:mnd // default configuration
var DefaultConfig = Config{
	Deterministic: false,
	Path: PathConfig{
		Count:  BiasedIntConfig{Min: 1, Med: 15, Max: 30},
		Length: BiasedIntConfig{Min: 1, Med: 3, Max: 5},
	},
	TaskLimiter:   defaultLimiterConfig,
	FunnelLimiter: defaultLimiterConfig,
	Launcher:      defaultLauncherConfig,
	Skimmer:       defaultSkimmerConfig,
	Funnel:        defaultFunnelConfig,
	Subjob:        SubjobConfig{MaxDepth: 3},
	Flow:          FlowConfig{ScopeProb: 0.25, StepsOnlyProb: 0.5},
	Lull:          defaultLullConfig,
	Forest:        defaultForestConfig,
	Pump:          defaultPumpConfig,
	Procs:         defaultProcsConfig,
	// Over 10,000 default plans (2026-11-28): ops max 2,330, body runs max
	// 3.9e5, estimated time max 25 s. Each bound is well above its maximum,
	// so no default plan is drawn again.
	Budget: BudgetConfig{
		MaxOps:      10_000,
		MaxBodyRuns: 1e6,
		MaxTime:     60 * time.Second,
		Procs:       4,
		RunCost:     70 * time.Microsecond,
		MaxDraws:    100,
	},
}

// Config controls plan generation. The Deterministic flag forces all
// probabilistic Step settings (Prob, SelfTime distribution width,
// ReturnErrorProb) to their deterministic-equivalent values so the
// generator produces plans whose execution counts are exactly bounded.
// Probabilistic mode (Deterministic = false) keeps distributions and
// probabilities, giving richer race-exposure but only Max-bounded
// assertions.
type Config struct {
	Deterministic bool
	Path          PathConfig
	TaskLimiter   LimiterConfig
	FunnelLimiter LimiterConfig
	Launcher      LauncherConfig
	Skimmer       SkimmerConfig
	Funnel        FunnelConfig
	Subjob        SubjobConfig
	Flow          FlowConfig
	Lull          LullConfig
	Forest        ForestConfig
	Pump          PumpConfig
	Procs         ProcsConfig
	Budget        BudgetConfig
}

type PathConfig struct {
	Count  BiasedIntConfig
	Length BiasedIntConfig
}

// BudgetConfig bounds a plan's expected cost (ExpectedCost) and its size
// during generation. NewPlan drops a drawn plan that is over any bound and
// draws again. A zero field is no bound. The bounds are generous: they cut
// the pathological tail, not large plans.
type BudgetConfig struct {
	// MaxOps bounds the plans and operations generated. It is checked while
	// the plan is generated, so a draw that grows without end stops early.
	// It is a count, not a clock, so that a seed names the same plan on any
	// machine.
	MaxOps int
	// MaxBodyRuns bounds PlanCost.BodyRuns.
	MaxBodyRuns float64
	// MaxTime bounds EstimatedTime.
	MaxTime time.Duration
	// Procs is the notional processor count for the CPU term, and RunCost
	// the processor time one body run costs beyond its self time. Both are
	// fixed, not read from the machine, for the same reason as MaxOps.
	Procs   int
	RunCost time.Duration
	// MaxDraws bounds the draws for one plan; NewPlan panics past it.
	MaxDraws int
}

// EstimatedTime estimates a plan's run time: the lull floor, plus the largest
// of the critical path, the limiter bound, and the CPU term (spin time and
// RunCost per body run, over Procs).
func (b BudgetConfig) EstimatedTime(c PlanCost) time.Duration {
	t := max(c.CriticalPath, c.LimiterBoundTime)
	if b.Procs > 0 {
		cpu := c.SpinTime + time.Duration(c.BodyRuns*float64(b.RunCost))
		t = max(t, cpu/time.Duration(b.Procs))
	}
	return c.LullFloor + t
}

func (b BudgetConfig) allows(c PlanCost) bool {
	if b.MaxBodyRuns > 0 && c.BodyRuns > b.MaxBodyRuns {
		return false
	}
	if b.MaxTime > 0 && b.EstimatedTime(c) > b.MaxTime {
		return false
	}
	return true
}
