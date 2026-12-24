// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool_test

import (
	"context"
	"flag"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/petenewcomb/streampool/internal/ctxpool"
	"github.com/petenewcomb/streampool/internal/sim"
)

// The simulation's plans are seeded. A run is a sequence of tuples; each
// tuple is Width plans that run concurrently, each Repeat times; a lane is
// one such sequence, and Parallel lanes run concurrently. Every unit has a
// seed of its own — run, lane, tuple, plan — and each derives the level
// below, so any unit is reproducible from one number. A hand-made tuple is
// given as a list of plan seeds.
//
// The seeds must survive every failure mode: a plan's seed is a value
// argument of runPlan, used after the run, so a timeout panic or a SIGQUIT
// dump prints it in that frame; the failure message and the panic recovery
// name it; and the run's own seed is written to stderr before anything
// runs, since a kill loses the test's buffered log.
var (
	simSequence = flag.Uint64("sim.sequence", 0, "seed of the run's plan sequence (0: from the clock)")
	simPlan     = flag.String("sim.plan", "", "comma-separated plan seeds forming one tuple, instead of a sequence")
	simChecks   = flag.Int("sim.checks", 100, "tuples per lane (a fifth under -short)")
	simWidth    = flag.Int("sim.width", 1, "plans per tuple, run concurrently")
	simRepeat   = flag.Int("sim.repeat", 1, "runs of each plan")
	simParallel = flag.Int("sim.parallel", 1, "lanes run concurrently, each its own sequence")
	simReuse    = flag.Bool("sim.reuse", false, "lend contexts again also with the race detector")
	simVariant  = flag.String("sim.variant", "", "comma-separated plan variants (see applyVariants)")
)

func TestBySimulation(t *testing.T) {
	if *simReuse {
		ctxpool.Reuse = true
	}
	planConfig := simPlanConfig()
	applyVariants(t, &planConfig, *simVariant)
	if *simPlan != "" {
		fields := strings.Split(*simPlan, ",")
		seeds := make([]uint64, 0, len(fields))
		for _, f := range fields {
			v, err := strconv.ParseUint(strings.TrimSpace(f), 0, 64)
			if err != nil {
				t.Fatalf("-sim.plan: %v", err)
			}
			seeds = append(seeds, v)
		}
		fmt.Fprintf(os.Stderr, "sim: tuple of %d given plans, repeat=%d\n", len(seeds), *simRepeat)
		runTuple(t, 0, seeds, *simRepeat, &planConfig)
		return
	}
	seq := *simSequence
	if seq == 0 {
		seq = uint64(time.Now().UnixNano()) //nolint:gosec // a clock reading as a seed
	}
	checks := *simChecks
	if testing.Short() {
		checks = max(1, checks/5) //nolint:mnd // rapid's convention for -short
	}
	fmt.Fprintf(os.Stderr, "sim: sequence %#x lanes=%d checks=%d width=%d repeat=%d\n",
		seq, *simParallel, checks, *simWidth, *simRepeat)
	runSequence(t, seq, *simParallel, checks, *simWidth, *simRepeat, &planConfig)
}

// runSequence runs lanes concurrent lanes, each the sequence named by its
// own seed derived from seq.
func runSequence(t *testing.T, seq uint64, lanes, checks, width, repeat int, cfg *sim.Config) {
	t.Helper()
	for lane := range lanes {
		laneSeed := sim.DeriveSeed(seq, lane)
		if lanes > 1 {
			fmt.Fprintf(os.Stderr, "sim: lane %d seed %#x\n", lane, laneSeed)
		}
		t.Run(fmt.Sprintf("lane%d", lane), func(t *testing.T) {
			if lanes > 1 {
				t.Parallel()
			}
			runLane(t, laneSeed, checks, width, repeat, cfg)
		})
	}
	if t.Failed() {
		t.Logf("sequence %#x failed", seq)
	}
}

func runLane(t *testing.T, laneSeed uint64, checks, width, repeat int, cfg *sim.Config) {
	t.Helper()
	for i := range checks {
		tupleSeed := sim.DeriveSeed(laneSeed, i)
		seeds := make([]uint64, width)
		for k := range seeds {
			seeds[k] = sim.DeriveSeed(tupleSeed, k)
		}
		if !runTuple(t, tupleSeed, seeds, repeat, cfg) {
			t.Logf("lane %#x failed at tuple %d (seed %#x)", laneSeed, i, tupleSeed)
			return
		}
	}
}

// runTuple runs the plans named by seeds concurrently, each repeat times,
// and reports whether all passed. tupleSeed is 0 for a hand-made tuple.
func runTuple(t *testing.T, tupleSeed uint64, seeds []uint64, repeat int, cfg *sim.Config) bool {
	t.Helper()
	name := "tuple"
	if tupleSeed != 0 {
		name = fmt.Sprintf("tuple-%x", tupleSeed)
	}
	return t.Run(name, func(t *testing.T) {
		for k, seed := range seeds {
			t.Run(fmt.Sprintf("plan-%x", seed), func(t *testing.T) {
				if len(seeds) > 1 {
					t.Parallel()
				}
				runPlan(t, seed, k, repeat, cfg)
			})
		}
	})
}

// runPlan generates the plan named by seed and runs it repeat times. seed is
// read after the runs on purpose: that keeps it in this frame's argument
// slot, so a dump taken while the plan runs prints it.
func runPlan(t *testing.T, seed uint64, index, repeat int, cfg *sim.Config) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("plan %#x (tuple index %d) panicked: %v", seed, index, r)
		}
	}()
	plan := sim.NewPlan(sim.NewRand(seed), cfg)
	t.Logf("plan %#x: expected %v\n%#v", seed, sim.ExpectedCost(plan), plan)
	ctx := context.Background()
	for i := range repeat {
		// Collect the garbage of generating and logging the plan (and of the
		// previous run) now, so that it does not bring a GC cycle into the run.
		runtime.GC()
		start := time.Now()
		ok := t.Run(fmt.Sprintf("run%d", i), func(t *testing.T) {
			if err := sim.Run(ctx, t, plan); err != nil {
				t.Errorf("plan %#x run %d: %v", seed, i, err)
			}
		})
		t.Logf("plan %#x run %d: %v", seed, i, time.Since(start))
		report, err := sim.TakeSelfTimeReport()
		t.Logf("plan %#x run %d selftime:%s", seed, i, report)
		if err != nil {
			t.Errorf("plan %#x run %d: %v", seed, i, err)
			return
		}
		if !ok {
			t.Errorf("plan %#x failed on run %d", seed, i)
			return
		}
	}
}

// applyVariants applies the named variants to cfg, in order. A variant
// turns one dimension of the generator off or all the way on, so a batch
// can bisect a failure across dimensions without editing the configuration.
func applyVariants(t *testing.T, cfg *sim.Config, list string) {
	t.Helper()
	for _, v := range strings.Split(list, ",") {
		switch strings.TrimSpace(v) {
		case "":
		case "zerodelay":
			cfg.Launcher.Body.SelfTime = sim.SelfTimeConfig{}
			cfg.Funnel.Accumulate.SelfTime = sim.SelfTimeConfig{}
			cfg.Funnel.Flush.SelfTime = sim.SelfTimeConfig{}
			cfg.Skimmer.Handle.SelfTime = sim.SelfTimeConfig{}
		case "nosubjob":
			cfg.Subjob.MaxDepth = 0
			cfg.Launcher.Body.Subjob.Add.Probability = 0
			cfg.Funnel.Accumulate.Subjob.Add.Probability = 0
			cfg.Funnel.Flush.Subjob.Add.Probability = 0
			cfg.Skimmer.Handle.Subjob.Add.Probability = 0
		case "upward":
			// Bodies of subjob plans submit into ancestor plans' sinks,
			// relayed through the pools on the way.
			cfg.Subjob.UpwardSubmitProb = 0.5
		case "noupward":
			cfg.Subjob.UpwardSubmitProb = 0
		// Variants that shrink the plan, for a small repro.
		case "fewpaths":
			cfg.Path.Count = sim.BiasedIntConfig{Min: 2, Med: 2, Max: 3}
		case "depth1":
			cfg.Subjob.MaxDepth = 1
		case "fewsinks":
			cfg.Funnel.Count = sim.BiasedIntConfig{Min: 1, Med: 1, Max: 1}
			cfg.Skimmer.Count = sim.BiasedIntConfig{Min: 1, Med: 1, Max: 2}
		case "onefunnel":
			cfg.Funnel.Count = sim.BiasedIntConfig{Min: 1, Med: 1, Max: 1}
		case "fewskimmers":
			cfg.Skimmer.Count = sim.BiasedIntConfig{Min: 1, Med: 2, Max: 4}
		case "skimdepth1":
			cfg.Skimmer.MaxDepth = 1
		case "allflow":
			cfg.Flow.ScopeProb = 1
		case "flowsteps":
			cfg.Flow.StepsOnlyProb = 1
		case "flowwhole":
			cfg.Flow.StepsOnlyProb = 0
		case "up1":
			cfg.Subjob.UpwardMaxLevels = 1
		case "depth2":
			cfg.Subjob.MaxDepth = 2
		case "nocancel":
			cfg.Subjob.CancelProb = 0
		case "fewlims":
			cfg.TaskLimiter.Count = sim.BiasedIntConfig{Min: 1, Med: 1, Max: 2}
			cfg.FunnelLimiter.Count = sim.BiasedIntConfig{Min: 1, Med: 1, Max: 1}
		case "skimsubjob":
			// Every skim handler drives a subwave. Subjob depth 1: at the
			// default depth 3 the subjobs multiply to p50 7e7 body runs, far
			// over the plan budget.
			cfg.Skimmer.Handle.Subjob.Add.Probability = 1
			cfg.Subjob.MaxDepth = 1
		case "noerr":
			cfg.Launcher.Body.ReturnErrorProb = 0
			cfg.Funnel.Accumulate.ReturnErrorProb = 0
			cfg.Funnel.Flush.ReturnErrorProb = 0
			cfg.Skimmer.Handle.ReturnErrorProb = 0
		case "path1":
			cfg.Path.Count = sim.BiasedIntConfig{Min: 1, Med: 1, Max: 1}
		case "pathshort":
			cfg.Path.Length = sim.BiasedIntConfig{Min: 1, Med: 1, Max: 1}
		case "allinherit":
			cfg.TaskLimiter.Inherit.Probability = 1
			cfg.FunnelLimiter.Inherit.Probability = 1
		case "noinherit":
			cfg.TaskLimiter.Inherit.Probability = 0
			cfg.FunnelLimiter.Inherit.Probability = 0
		case "gateddrain":
			cfg.Skimmer.LimiterBind.Probability = 1
			cfg.Funnel.FlushLimiterBind.Probability = 1
		case "gatedskim":
			cfg.Skimmer.LimiterBind.Probability = 1
			cfg.Funnel.FlushLimiterBind.Probability = 0
		case "gatedflush":
			cfg.Skimmer.LimiterBind.Probability = 0
			cfg.Funnel.FlushLimiterBind.Probability = 1
		case "nogateddrain":
			cfg.Skimmer.LimiterBind.Probability = 0
			cfg.Funnel.FlushLimiterBind.Probability = 0
		case "noweighted":
			cfg.TaskLimiter.Weighted.Probability = 0
			cfg.FunnelLimiter.Weighted.Probability = 0
		case "noscatter":
			cfg.Launcher.ScatterCount = sim.BiasedIntConfig{}
			cfg.Funnel.ScatterCount = sim.BiasedIntConfig{}
			cfg.Skimmer.ScatterCount = sim.BiasedIntConfig{}
		case "nolull":
			cfg.Lull.Prob = 0
		case "noforest":
			cfg.Forest.Prob = 0
		case "nopump":
			cfg.Pump.Prob = 0
		case "allpump":
			cfg.Pump.Prob = 1
		case "noprocs":
			cfg.Procs.Prob = 0
		case "allprocs":
			cfg.Procs.Prob = 1
		default:
			t.Fatalf("-sim.variant: unknown variant %q", v)
		}
	}
}

// simPlanConfig is the generator configuration the test runs with.
func simPlanConfig() sim.Config {
	// Build a simulation plan
	planConfig := sim.DefaultConfig

	if testing.Short() {
		// Adjust planConfig to shorten test
		planConfig.Path.Count = sim.BiasedIntConfig{Min: 1, Med: 5, Max: 10}
		planConfig.Path.Length = sim.BiasedIntConfig{Min: 1, Med: 2, Max: 3}
	}

	// The below commented configuration lines are provided to help reduce
	// test complexity and diagnose uncovered issues.

	//nolint:gocritic // ignore commented-out code
	// planConfig.Path.Count = sim.BiasedIntConfig{Min: 1, Med: 1, Max: 1}
	// planConfig.Path.Length = sim.BiasedIntConfig{Min: 1, Med: 1, Max: 1}
	// planConfig.streampool.Task.UseFunnel.Probability = 0
	// planConfig.Funnel.Flush.Probability = 0

	//nolint:gocritic // ignore commented-out code
	// planConfig.streampool.Task.Func.ReturnError.Probability = 0
	// planConfig.Funnel.Func.ReturnError.Probability = 0
	// planConfig.Skim.Func.ReturnError.Probability = 0

	//nolint:gocritic // ignore commented-out code
	// planConfig.Subjob.MaxDepth = 0
	// planConfig.streampool.Task.Func.Subjob.Add.Probability = 0
	// planConfig.Funnel.Func.Subjob.Add.Probability = 0
	// planConfig.Skim.Func.Subjob.Add.Probability = 0
	// planConfig.Lull.Prob = 0
	// planConfig.Forest.Prob = 0
	// planConfig.Pump.Prob = 0

	//nolint:gocritic // ignore commented-out code
	// planConfig.Funnel.Count = sim.BiasedIntConfig{Min: 1, Med: 1, Max: 1}
	// planConfig.Skim.Count = sim.BiasedIntConfig{Min: 1, Med: 1, Max: 1}
	// planConfig.TaskPool.Count = sim.BiasedIntConfig{Min: 1, Med: 1, Max: 1}
	// planConfig.TaskPool.ConcurrencyLimit = sim.BiasedIntConfig{Min: 1, Med: 1, Max: 1}
	// planConfig.FunnelPool.Count = sim.BiasedIntConfig{Min: 1, Med: 1, Max: 1}
	// planConfig.FunnelPool.ConcurrencyLimit = sim.BiasedIntConfig{Min: 1, Med: 1, Max: 1}

	//nolint:gocritic // ignore commented-out code
	// planConfig.Launcher.Body.SelfTime = sim.SelfTimeConfig{}
	// planConfig.Funnel.Accumulate.SelfTime = sim.SelfTimeConfig{}
	// planConfig.Funnel.Flush.SelfTime = sim.SelfTimeConfig{}
	// planConfig.Skimmer.Handle.SelfTime = sim.SelfTimeConfig{}

	return planConfig
}
