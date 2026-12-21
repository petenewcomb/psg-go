// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package sim

import (
	"context"
	"fmt"
	"time"

	"github.com/petenewcomb/streampool/internal/timerp"
)

// A workload that lives long has quiet spells: submissions stop, the work in
// flight drains, the pools scale to zero, and then work arrives again at
// the same wave, the same limiters, the same funnels. A plan's top-level
// steps run in sequence against one wave, so a Lull among them is that
// quiet spell, and what follows it is the return of load from cold.

// LullConfig controls the Lull steps a top-level plan gets. Prob is the
// chance a plan has any; Count is how many; Duration is how long each
// waits, drawn around the pools' idle timeout so that some lulls let the
// workers exit and some do not. Subjob plans never get lulls: a lull inside
// a body would hold the body's permits for its whole length, which is a
// different test.
type LullConfig struct {
	Prob     float64
	Count    BiasedIntConfig
	Duration BiasedDurationConfig
}

//nolint:mnd // default configuration
var defaultLullConfig = LullConfig{
	Prob:     0.05,
	Count:    BiasedIntConfig{Min: 1, Med: 1, Max: 3},
	Duration: BiasedDurationConfig{Min: 100 * time.Millisecond, Med: 1500 * time.Millisecond, Max: 4 * time.Second},
}

// Lull is a top-level step that submits nothing and waits for Wait.
type Lull struct {
	Wait time.Duration
}

func (l Lull) Duration() time.Duration { return l.Wait }

func (l Lull) Dump(fs fmt.State, _ string) {
	_, _ = fmt.Fprintf(fs, "lull %v", l.Wait)
}

// drawLulls draws a top-level plan's Lull steps.
func drawLulls(r *Rand, lc *LullConfig) []Step {
	if !(BiasedBoolConfig{Probability: lc.Prob}).Draw(r) {
		return nil
	}
	n := lc.Count.Draw(r)
	steps := make([]Step, 0, n)
	for range n {
		steps = append(steps, Lull{Wait: lc.Duration.Draw(r)})
	}
	return steps
}

// wait spends the lull, or ends early with the context.
func (l Lull) wait(ctx context.Context) error {
	timer := timerp.Get()
	defer timerp.Put(timer)
	timerp.Reset(timer, l.Wait)
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
