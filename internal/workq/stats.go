// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package workq

import (
	"fmt"
	"strings"
	"sync/atomic"
)

// This file is TEMPORARY census instrumentation (WORKING_NOTES 2026-09-01):
// it attributes sweeps, attempts, and starts to the trigger that drove each
// pass, so the doomed-retry cost can be charged to its wake sources.
// Measurement only; removable with the selectivity/hints decision.

// SweepTrigger classifies what drove a controller pass.
type SweepTrigger int

const (
	// TrigInitial is a blocking drive's first pass.
	TrigInitial SweepTrigger = iota
	// TrigPump is a non-blocking try (a wave pump's TryExecuteOne).
	TrigPump
	// TrigNamedWake is a pass after a park returned a conserved wake.
	TrigNamedWake
	// TrigNudge is a pass after a park returned a valueless wake.
	TrigNudge
	// TrigEpoch is a re-sweep forced by the epoch moving during the sweep.
	TrigEpoch
	// TrigPostAdd is a pass after new work was accepted without a park.
	TrigPostAdd

	trigCount
)

var trigNames = [trigCount]string{"initial", "pump", "named-wake", "nudge", "epoch", "post-add"}

// CensusRow counts one trigger class's passes and their outcomes.
type CensusRow struct {
	Sweeps            atomic.Int64
	FreshAttempts     atomic.Int64
	FreshStarts       atomic.Int64
	PostponedAttempts atomic.Int64
	PostponedStarts   atomic.Int64
}

// Census attributes controller passes to their triggers, and counts the
// wake mints and relay outcomes the nudge classes are fed by.
var Census struct {
	Rows [trigCount]CensusRow

	// wakeOrSpawn outcomes.
	WakeDeliveredNamed atomic.Int64 // conserved wake took a parked worker
	WakeDeliveredNudge atomic.Int64 // valueless wake took a parked worker
	WakeHeldForSpawn   atomic.Int64 // conserved wake held; worker spawned
	WakeSpawnNudge     atomic.Int64 // valueless wake spawned a worker
	WakeMissNoCopy     atomic.Int64 // miss on a queue that mints no workers

	// Postpone reasons: every non-start return of a postponable attempt
	// counts exactly one, by what gated it.
	PostponePool       atomic.Int64 // a permit-pool gate miss
	PostponeDownstream atomic.Int64 // gate-ready, but the inner post could not start
	PostponeGovernor   atomic.Int64 // wave backpressure (governor)
	PostponeQueueSpace atomic.Int64 // skim-queue space
	PostponeExecutor   atomic.Int64 // executor hand-off refused

	// Valueless-wake mint sites.
	GovernorClears    atomic.Int64 // downstream reached zero
	GovernorGradual   atomic.Int64 // the even-count partial-clearing arm
	SupplyExcessFresh atomic.Int64 // queueFresh's excess-work signal
	SupplyExpedite    atomic.Int64 // Expedite's promote-and-signal
	SupplyForceFresh  atomic.Int64 // ForceFresh's promote-and-signal
	SupplySchedTimer  atomic.Int64 // the scheduled-work timer fired
}

// CensusString renders the census for a test log.
func CensusString() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%-11s %9s %9s %8s %9s %8s %7s\n",
		"trigger", "sweeps", "fresh", "fstart", "postp", "pstart", "doomed%")
	for i := range trigCount {
		r := &Census.Rows[i]
		const percent = 100
		pa, ps := r.PostponedAttempts.Load(), r.PostponedStarts.Load()
		doomed := 0.0
		if pa > 0 {
			doomed = percent * float64(pa-ps) / float64(pa)
		}
		fmt.Fprintf(&b, "%-11s %9d %9d %8d %9d %8d %6.1f%%\n",
			trigNames[i], r.Sweeps.Load(),
			r.FreshAttempts.Load(), r.FreshStarts.Load(), pa, ps, doomed)
	}
	fmt.Fprintf(&b, "wakes: deliveredNamed=%d deliveredNudge=%d heldForSpawn=%d spawnNudge=%d missNoCopy=%d\n",
		Census.WakeDeliveredNamed.Load(), Census.WakeDeliveredNudge.Load(),
		Census.WakeHeldForSpawn.Load(), Census.WakeSpawnNudge.Load(), Census.WakeMissNoCopy.Load())
	fmt.Fprintf(&b, "postpones: pool=%d downstream=%d governor=%d queueSpace=%d executor=%d\n",
		Census.PostponePool.Load(), Census.PostponeDownstream.Load(),
		Census.PostponeGovernor.Load(), Census.PostponeQueueSpace.Load(),
		Census.PostponeExecutor.Load())
	fmt.Fprintf(&b, "mints: governorClear=%d governorGradual=%d excessFresh=%d expedite=%d forceFresh=%d schedTimer=%d",
		Census.GovernorClears.Load(), Census.GovernorGradual.Load(),
		Census.SupplyExcessFresh.Load(), Census.SupplyExpedite.Load(),
		Census.SupplyForceFresh.Load(), Census.SupplySchedTimer.Load())
	return b.String()
}
