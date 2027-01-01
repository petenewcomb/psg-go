// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package sim

import (
	"context"
	"fmt"
	"time"

	"github.com/petenewcomb/streampool/internal/gomaxprocs"
	"github.com/petenewcomb/streampool/internal/timerp"
)

// SelfTimeKind is how a body spends a SelfTime step. Each kind waits for the
// drawn duration by a different mechanism, and the mechanism is the point:
//
//   - Spin burns CPU until the deadline. Exact at any duration; models
//     computation; the goroutine never parks.
//   - Kernel blocks in a read on a kernel timer (timerfd on Linux), so the
//     wait ends with a real wake-up through the runtime's poller, the path a
//     socket read takes. Exact below a millisecond. Where the platform has
//     no such timer it falls back to Spin.
//   - Sleep parks on time.Sleep. The runtime rounds any delay under a
//     millisecond up to one, so a Sleep draws no shorter than that and is
//     used sparingly: a plan of thousands of bodies each sleeping "1 µs" was
//     spending most of its wall time in that floor.
type SelfTimeKind int

const (
	SelfTimeSpin SelfTimeKind = iota
	SelfTimeKernel
	SelfTimeSleep
)

func (k SelfTimeKind) String() string {
	switch k {
	case SelfTimeSpin:
		return "spin"
	case SelfTimeKernel:
		return "kernel"
	case SelfTimeSleep:
		return "sleep"
	}
	return fmt.Sprintf("SelfTimeKind(%d)", int(k))
}

// SelfTimeConfig controls the SelfTime steps a body gets: how many in a row
// (Count), the duration distribution of each kind, and the weights the kind
// is drawn by. A zero value yields no SelfTime steps at all.
type SelfTimeConfig struct {
	Count  BiasedIntConfig
	Spin   BiasedDurationConfig
	Kernel BiasedDurationConfig
	Sleep  BiasedDurationConfig
	// SpinProb, KernelProb, SleepProb weight the kind draw; they need not sum
	// to one. The platform default gives Kernel no weight where it is
	// unavailable and moves part of it to Sleep, so bodies still wake for real.
	SpinProb, KernelProb, SleepProb float64
}

// The per-body defaults: mostly one step, up to three; a kernel wait around
// 100 µs; a rare sleep of a millisecond or a few.
const (
	defaultSelfTimeMaxCount = 3
	defaultKernelMin        = 50 * time.Microsecond
	defaultKernelMed        = 100 * time.Microsecond
	defaultKernelMax        = time.Millisecond
	defaultSleepMin         = time.Millisecond
	defaultSleepMed         = time.Millisecond
	defaultSleepMax         = 5 * time.Millisecond
)

// defaultSelfTime is the per-body default at the given spin scale.
func defaultSelfTime(spin BiasedDurationConfig) SelfTimeConfig {
	return SelfTimeConfig{
		Count:      BiasedIntConfig{Min: 1, Med: 1, Max: defaultSelfTimeMaxCount},
		Spin:       spin,
		Kernel:     BiasedDurationConfig{Min: defaultKernelMin, Med: defaultKernelMed, Max: defaultKernelMax},
		Sleep:      BiasedDurationConfig{Min: defaultSleepMin, Med: defaultSleepMed, Max: defaultSleepMax},
		SpinProb:   defaultKindProbs[SelfTimeSpin],
		KernelProb: defaultKindProbs[SelfTimeKernel],
		SleepProb:  defaultKindProbs[SelfTimeSleep],
	}
}

// drawSelfTimes draws a body's run of SelfTime steps. In Deterministic mode
// each duration distribution collapses to its median.
func drawSelfTimes(r *Rand, config *Config, sc *SelfTimeConfig, name string) []Step {
	n := sc.Count.Draw(r)
	steps := make([]Step, 0, n)
	for range n {
		kind := drawSelfTimeKind(r, sc)
		var dist BiasedDurationConfig
		switch kind {
		case SelfTimeSpin:
			dist = sc.Spin
		case SelfTimeKernel:
			dist = sc.Kernel
		case SelfTimeSleep:
			dist = sc.Sleep
		}
		if config.Deterministic {
			dist = BiasedDurationConfig{Min: dist.Med, Med: dist.Med, Max: dist.Med}
		}
		steps = append(steps, SelfTime{Kind: kind, Dist: dist})
	}
	return steps
}

// drawSelfTimeKind picks a kind by the configured weights: sleep first, then
// kernel among the rest, else spin.
func drawSelfTimeKind(r *Rand, sc *SelfTimeConfig) SelfTimeKind {
	total := sc.SpinProb + sc.KernelProb + sc.SleepProb
	if total <= 0 {
		return SelfTimeSpin
	}
	if (BiasedBoolConfig{Probability: sc.SleepProb / total}).Draw(r) {
		return SelfTimeSleep
	}
	if rest := sc.SpinProb + sc.KernelProb; rest > 0 &&
		(BiasedBoolConfig{Probability: sc.KernelProb / rest}).Draw(r) {
		return SelfTimeKernel
	}
	return SelfTimeSpin
}

// SelfTime represents time spent processing or waiting within a body, by
// the mechanism Kind names. Dist captures a distribution for
// per-invocation duration draws. In Deterministic mode the distribution
// collapses to a fixed value (Min = Med = Max); in probabilistic mode each
// invocation draws a fresh duration, exercising timing variance for race
// exposure.
//
// SelfTime has no Prob field — it is the only Step variant that always
// fires. A SelfTime of zero duration (or near-zero) is the equivalent
// of a "skipped" step.
type SelfTime struct {
	Kind SelfTimeKind
	Dist BiasedDurationConfig
}

var _ Step = SelfTime{}

// Duration returns the median (Med) duration — the value the
// runtime uses for SelfTime waits. Path-budget accounting and
// MaxPathDuration assertions are pinned to this value.
func (st SelfTime) Duration() time.Duration {
	return st.Dist.Med
}

func (st SelfTime) Dump(fs fmt.State, indent string) {
	if st.Dist.Min == st.Dist.Max {
		_, _ = fmt.Fprintf(fs, "%v %v self time", st.Dist.Med, st.Kind)
	} else {
		_, _ = fmt.Fprintf(fs, "%v self time ~[%v,%v,%v]", st.Kind, st.Dist.Min, st.Dist.Med, st.Dist.Max)
	}
}

// wait spends the step's duration by its kind. Only Sleep watches ctx: the
// other two are bounded by their draws, which are short.
func (st SelfTime) wait(ctx context.Context) error {
	d := st.Duration()
	if d <= 0 {
		return nil
	}
	clears := raceClears()
	start := time.Now()
	procs := gomaxprocs.Current()
	defer func() {
		oneProc := procs == 1 || gomaxprocs.Current() == 1
		got := time.Since(start)
		recordSelfTime(ctx, st.Kind, oneProc, raceClears() != clears, d, got)
	}()
	switch st.Kind {
	case SelfTimeSpin:
		spinFor(d)
	case SelfTimeKernel:
		kernelWait(d)
	case SelfTimeSleep:
		timer := timerp.Get()
		defer timerp.Put(timer)
		timerp.Reset(timer, d)
		select {
		case <-timer.C:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// spinFor burns CPU until d has passed.
func spinFor(d time.Duration) {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
	}
}
