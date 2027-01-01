// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package sim

import (
	"fmt"
	"time"
)

type SubjobConfig struct {
	MaxDepth int
	// PathCountShrinkDivisor narrows each subplan: its path count draws with
	// Med and Max divided by this, level by level, alongside the path-length
	// halving every subplan gets. 0 or 1 leaves the width alone. Total plan
	// size at depth d is then bounded by a geometric sum rather than a
	// product, which is what keeps the deepest draws affordable where each
	// operation is expensive — under the race detector, a plan of 37 full-
	// width subplans ran 215 s plain and past 90 minutes.
	PathCountShrinkDivisor int
	// CancelProb is the plan-time probability that a generated subjob is
	// marked for mid-flight cancellation: a designated launcher's body
	// cancels the subwave's context when it runs. This exercises the
	// error/cancellation/teardown paths — e.g. a limiter permit discarded
	// when a blocked acquire is cancelled coincident with a grant. The
	// trigger is structural and baked into the plan; only the scheduling
	// that decides what is blocked at cancel time is nondeterministic.
	CancelProb float64
	// UpwardSubmitProb is the per-Func probability that a body of a subjob
	// plan submits one value into a sink of an ANCESTOR plan (SubmitUp):
	// an upward dispatch. It is 0 by default; the "upward" variant sets it.
	UpwardSubmitProb float64
	// UpwardMaxLevels bounds SubmitUp.Levels; 0 is no bound.
	UpwardMaxLevels int
}

// SubmitUp submits one value from a subjob body into a sink of the plan
// Levels above (1 = the parent). The sink is resolved at run time: Kind if
// the target has one, else the other kind; Pick modulo the target's count.
type SubmitUp struct {
	Levels int
	Kind   SinkKind
	Pick   int
}

var _ Step = SubmitUp{}

func (s SubmitUp) Duration() time.Duration { return 0 }

func (s SubmitUp) Dump(fs fmt.State, indent string) {
	_, _ = fmt.Fprintf(fs, "submit up %d to %s pick=%d", s.Levels, s.Kind, s.Pick)
}

// SubjobOpRef identifies a Plan op (Launcher / Funnel / Skimmer)
// inside a Subjob's nested Plan that the parent body is permitted to
// reference. The runtime adapter registers these into a parent-visible
// handle table when the Subjob step starts, letting parent bodies call
// Start / Submit on the subjob's ops while the Subjob's scope is alive.
type SubjobOpRef struct {
	Kind  SubjobOpKind
	Index int
}

type SubjobOpKind int

const (
	SubjobOpLauncher SubjobOpKind = iota
	SubjobOpFunnel
	SubjobOpSkimmer
)

func (k SubjobOpKind) String() string {
	switch k {
	case SubjobOpLauncher:
		return "Launcher"
	case SubjobOpFunnel:
		return opNameFunnel
	case SubjobOpSkimmer:
		return opNameSkimmer
	default:
		return fmt.Sprintf("SubjobOpKind(%d)", k)
	}
}

// Subjob represents nested-Plan execution as a Step. The nested Plan
// runs in its own scope (v1 — exercises cross-scope boundary code);
// ParentExposedOps lists the subjob's ops whose handles are made
// available to the enclosing controller's parent-visible registry,
// enabling bidirectional cross-scope Submit between parent bodies and
// subjob ops while the Subjob step is in flight.
//
// Prob is the probability the subjob actually runs on each invocation
// of the enclosing body. In Deterministic mode Prob is 1.0.
type Subjob struct {
	Prob             float64
	Plan             *Plan
	ParentExposedOps []SubjobOpRef
}

var _ Step = Subjob{}

func (sj Subjob) Duration() time.Duration {
	return sj.Plan.MaxPathDuration
}

func (sj Subjob) Dump(fs fmt.State, indent string) {
	planIndent := indent + "  "
	probPart := ""
	if sj.Prob != 1 {
		probPart = fmt.Sprintf(" p=%.3f", sj.Prob)
	}
	_, _ = fmt.Fprintf(fs, "subjob%s exposed=%v:\n%s", probPart, sj.ParentExposedOps, planIndent)
	sj.Plan.Dump(fs, planIndent)
}
