// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool_test

import (
	"context"
	"fmt"
	"time"

	// Superfluous alias needed to work around
	// https://github.com/golang/go/issues/12794
	"github.com/petenewcomb/streampool"
	"github.com/petenewcomb/streampool/internal/exmpclk"
)

// Observable uses psg to run a few tasks and produce logging that demonstrate
// the sequence of events.
func Example_observable() {
	// VirtualClock: the timeline is driven entirely by clock.Sleep, so virtual time keeps
	// the printed timestamps deterministic regardless of real-sleep jitter or co-running
	// test load (the framework still runs the work concurrently for real).
	var clock exmpclk.VirtualClock
	clock.Start()
	msSinceStart := func() int64 {
		return clock.Elapsed(10 * time.Millisecond).Milliseconds()
	}

	// Define a result aggregation function, which will run in the top-level
	// goroutine from within calls to Start and Drain.
	var results []string
	skimmer := streampool.NewFnSkimmer(
		func(ctx context.Context, result string, err error) error {
			clock.Sleep(10 * time.Millisecond)
			fmt.Printf("%3dms:   skimmed result %q\n", msSinceStart(), result)
			// Safe because skim will only ever be called from the current
			// goroutine within calls to Start and Drain below.
			results = append(results, result)
			return err
		},
	)

	// Limit dispatch concurrency to 2.
	limit := streampool.NewSemaphore(2)

	// Define a factory to bind task-specific inputs and resources into a
	// Launcher. Tasks A and C Submit a result to the skimmer; B, whose
	// completion is what lets C launch, submits nothing, so the sequence of
	// events is fixed by the limit alone.
	newRunner := func(taskName string) streampool.TaskLauncher {
		return streampool.NewTaskLauncher(func(ctx context.Context) error {
			// Simulate latency
			switch taskName {
			case "A":
				clock.Sleep(60 * time.Millisecond)
			case "B":
				clock.Sleep(10 * time.Millisecond)
			case "C":
				clock.Sleep(30 * time.Millisecond)
			}
			fmt.Printf("%3dms:   task %q complete\n", msSinceStart(), taskName)
			if taskName == "B" {
				return nil
			}
			// Return mock data
			return skimmer.Submit(ctx, "result for task "+taskName)
		}).WithLimits(limit)
	}

	err := streampool.WithPool(context.Background(), func(ctx context.Context) error {
		// Create a scatter-gather wave
		wave := streampool.NewWave(ctx)

		// Launch some tasks
		fmt.Println("starting job")
		for _, taskName := range []string{"A", "B", "C"} {
			err := newRunner(taskName).In(wave).Start(ctx)
			if err != nil {
				fmt.Printf("error launching task %q: %v\n", taskName, err)
			}
			fmt.Printf("%3dms: launched task %q\n", msSinceStart(), taskName)
		}

		// Wait a bit to ensure stable output
		clock.Sleep(10 * time.Millisecond)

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
		fmt.Printf("results[%d]=%q\n", i, result)
	}

	// Output:
	// starting job
	//   0ms: launched task "A"
	//   0ms: launched task "B"
	//  10ms:   task "B" complete
	//  10ms: launched task "C"
	//  20ms: skimming remaining tasks
	//  40ms:   task "C" complete
	//  50ms:   skimmed result "result for task C"
	//  60ms:   task "A" complete
	//  70ms:   skimmed result "result for task A"
	//  70ms: skimming complete
	// results[0]="result for task C"
	// results[1]="result for task A"
}
