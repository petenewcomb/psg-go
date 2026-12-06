// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package sim

import (
	"context"
	"sync"

	"github.com/stretchr/testify/assert"
)

// A wave in a service is rarely one goroutine's. Several goroutines submit
// into it, and several skim it: the wave's skim methods are safe to call
// concurrently, and concurrent callers share the results between them. A
// plan's pumps are those extra goroutines. Each pump runs its own share of
// the plan's top-level steps, in order, concurrently with the plan's own
// goroutine and the other pumps, and then skims the wave until it is done.
// A pump that drew no steps only skims. The plan's own goroutine still
// closes the wave, after every step of every pump has run.

// PumpConfig controls the pumps a plan gets. Prob is the chance a plan has
// any; Count is how many. Each top-level step is then assigned to the
// plan's own goroutine or to one of the pumps, uniformly.
type PumpConfig struct {
	Prob  float64
	Count BiasedIntConfig
}

//nolint:mnd // default configuration
var defaultPumpConfig = PumpConfig{
	Prob:  0.25,
	Count: BiasedIntConfig{Min: 1, Med: 1, Max: 3},
}

// drawPumps draws the plan's pump count and assigns its steps: StepPump[i]
// names the goroutine that runs Steps[i], 0 for the plan's own.
func drawPumps(r *Rand, pc *PumpConfig, plan *Plan) {
	if !(BiasedBoolConfig{Probability: pc.Prob}).Draw(r) {
		return
	}
	plan.Pumps = pc.Count.Draw(r)
	plan.StepPump = make([]int, len(plan.Steps))
	for i := range plan.StepPump {
		plan.StepPump[i] = r.IntRange(0, plan.Pumps)
	}
}

// stepPump names the goroutine Steps[i] runs on: 0 for the plan's own.
func (p *Plan) stepPump(i int) int {
	if p.StepPump == nil {
		return 0
	}
	return p.StepPump[i]
}

// runPumps starts the plan's pumps. Each runs its steps through runSteps
// under stepsCtx, waits until every goroutine's steps are through
// (stepsDone, which the caller also counts its own steps in), and then
// drains the wave under skimCtx; done is released when the pump has
// finished draining. The two contexts differ under a steps-only
// flow scope: the scope's ctx is released when the scope exits, which
// happens when the steps are through, so the skimming that follows runs
// under the run's own ctx, as the drain does.
func (c *controller) runPumps(
	stepsCtx, skimCtx context.Context, t assert.TestingT, runSteps func(ctx context.Context, pump int),
	stepsDone, done *sync.WaitGroup,
) {
	for pump := 1; pump <= c.Plan.Pumps; pump++ {
		stepsDone.Add(1)
		done.Add(1)
		go func() {
			defer done.Done()
			runSteps(stepsCtx, pump)
			stepsDone.Done()
			// A drain closes the wave, after which a top-level dispatch
			// panics, so a pump drains only once every pump's steps are
			// through.
			stepsDone.Wait()
			c.skimUntilDone(skimCtx, t, c.Wave.Drain)
		}()
	}
}

// skimUntilDone drives skim to completion: an expected handler error is a
// reason to call again, a cancellation or the wave's end is the end, and
// anything else fails the plan.
func (c *controller) skimUntilDone(ctx context.Context, t assert.TestingT, skim func(context.Context) error) {
	for {
		err := skim(ctx)
		if d := classify(err); d == dispRetry {
			// Skimmer.Handle returned an error as expected.
			continue
		} else if d == dispFail {
			assert.New(t).NoError(err)
		}
		return
	}
}
