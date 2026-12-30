// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool_test

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	// Superfluous alias needed to work around
	// https://github.com/golang/go/issues/12794
	"github.com/petenewcomb/streampool"
	"github.com/petenewcomb/streampool/internal/exmpclk"
)

// ExampleFunnel demonstrates how funnels can efficiently aggregate
// results from multiple tasks before emitting a funneld result.
func ExampleFunnel() {
	// VirtualClock: the timeline is driven entirely by clock.Sleep, so virtual time keeps
	// the printed timestamps deterministic regardless of real-sleep jitter or co-running
	// test load (the framework still runs the work concurrently for real).
	var clock exmpclk.VirtualClock
	clock.Start()
	msSinceStart := func() int64 {
		return clock.Elapsed(10 * time.Millisecond).Milliseconds()
	}

	var inFlight atomic.Int32

	// Define the results array
	var results []map[string]int

	skimFn := func(ctx context.Context, result map[string]int, err error) error {
		fmt.Printf("%3dms:   skimming result counts: %v\n", msSinceStart(), result)
		// Safe because skimFn will only ever be called from the current
		// goroutine within calls to Start and Drain below.
		results = append(results, result)
		return err
	}

	err := streampool.WithPool(context.Background(), func(ctx context.Context) error {
		// NewWave returns a fresh, open Wave of the pool; Drain below closes it
		// and skims its results.
		wave := streampool.NewWave(ctx)

		// Limit concurrent tasks to 2. A task's accumulate is part of the task: its
		// permit is free again once the submit has returned.
		taskLimit := streampool.NewSemaphore(2)

		funnelPool := wave

		// Define a result aggregation function and create a funneld skim/funnel operation
		skimmer := streampool.NewFnSkimmer(skimFn).In(wave)

		// The streampool.Accumulator factory captures the downstream skimmer in its
		// closure and Submits the aggregated map from inside FlushFn — there is no
		// framework-routed output type.
		newAccumulator := streampool.NewAccumulatorFactory(func() streampool.Accumulator[string] {
			var counts map[string]int

			return streampool.FuncAccumulator[string]{
				AccumulateFn: func(ctx context.Context, result string, err error) (streampool.FlushPlan, error) {
					clock.Sleep(10 * time.Millisecond)
					if counts == nil {
						fmt.Printf("%3dms:   created new funnel\n", msSinceStart())
						counts = make(map[string]int)
					}
					counts[result]++
					fmt.Printf("%3dms:   funneld %q, result counts now: %v\n", msSinceStart(), result, counts)
					return streampool.FlushAtClose(), nil
				},
				FlushFn: func(ctx context.Context) error {
					fmt.Printf("%3dms:   flushing result counts: %v\n", msSinceStart(), counts)
					return skimmer.Submit(ctx, counts)
				},
			}
		})

		// Create a Funnel operation. No Skimmer arg — the streampool.Accumulator
		// body routes results downstream via Submit.
		funnelOp := streampool.NewFunnel(newAccumulator).In(funnelPool)

		// Build a Launcher factory: the task body submits its result to
		// funnelOp from inside the task context.
		newRunner := func(number int, delay time.Duration, result string) streampool.TaskLauncher {
			return streampool.NewTaskLauncher(func(ctx context.Context) error {
				// Simulate a long-running task
				clock.Sleep(delay)
				fmt.Printf("%3dms:   task %d (%v -> %q) complete, in-flight count now %d\n",
					msSinceStart(), number, delay, result, inFlight.Add(-1))
				return funnelOp.Submit(ctx, result)
			}).WithLimits(taskLimit)
		}

		// Launch some tasks
		fmt.Println("starting job")
		for i, spec := range []struct {
			delay  time.Duration
			result string
		}{
			{10 * time.Millisecond, "A"}, // will launch at 0ms, complete at 10ms, funnel at 20ms
			{60 * time.Millisecond, "B"}, // will launch at 0ms, complete at 60ms, funnel at 70ms
			{20 * time.Millisecond, "C"}, // will launch at 20ms, complete at 40ms, funnel at 50ms
			{40 * time.Millisecond, "D"}, // will launch at 50ms, complete at 90ms, funnel at 100ms
			{40 * time.Millisecond, "A"}, // will launch at 70ms, complete at 110ms, funnel at 120ms
		} {
			err := newRunner(i+1, spec.delay, spec.result).In(wave).Start(ctx)
			if err != nil {
				fmt.Printf("error launching task %d (%v -> %q): %v\n", i+1, spec.delay, spec.result, err)
			}
			fmt.Printf("%3dms: launched task %d: (%v -> %q), in-flight count now %d\n",
				msSinceStart(), i+1, spec.delay, spec.result, inFlight.Add(1))
		}

		// Wait for all tasks to complete
		fmt.Printf("%3dms: skimming remaining tasks\n", msSinceStart())
		return wave.Drain(ctx)
	})
	if err != nil {
		fmt.Printf("error during skim: %v\n", err)
	}
	fmt.Printf("%3dms: skimming complete\n", msSinceStart())

	// Print the aggregated results
	for i, result := range results {
		fmt.Printf("results[%d]=%v\n", i, result)
	}

	// Output:
	// starting job
	//   0ms: launched task 1: (10ms -> "A"), in-flight count now 1
	//   0ms: launched task 2: (60ms -> "B"), in-flight count now 2
	//  10ms:   task 1 (10ms -> "A") complete, in-flight count now 1
	//  20ms:   created new funnel
	//  20ms:   funneld "A", result counts now: map[A:1]
	//  20ms: launched task 3: (20ms -> "C"), in-flight count now 2
	//  40ms:   task 3 (20ms -> "C") complete, in-flight count now 1
	//  50ms:   funneld "C", result counts now: map[A:1 C:1]
	//  50ms: launched task 4: (40ms -> "D"), in-flight count now 2
	//  60ms:   task 2 (60ms -> "B") complete, in-flight count now 1
	//  70ms:   funneld "B", result counts now: map[A:1 B:1 C:1]
	//  70ms: launched task 5: (40ms -> "A"), in-flight count now 2
	//  70ms: skimming remaining tasks
	//  90ms:   task 4 (40ms -> "D") complete, in-flight count now 1
	// 100ms:   funneld "D", result counts now: map[A:1 B:1 C:1 D:1]
	// 110ms:   task 5 (40ms -> "A") complete, in-flight count now 0
	// 120ms:   funneld "A", result counts now: map[A:2 B:1 C:1 D:1]
	// 120ms:   flushing result counts: map[A:2 B:1 C:1 D:1]
	// 120ms:   skimming result counts: map[A:2 B:1 C:1 D:1]
	// 120ms: skimming complete
	// results[0]=map[A:2 B:1 C:1 D:1]
}
