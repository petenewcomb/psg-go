// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package sim

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"time"

	"github.com/petenewcomb/streampool/internal/gomaxprocs"
	"github.com/petenewcomb/streampool/internal/timerp"
)

// GOMAXPROCS can change while a program runs: the program can set it, and the
// runtime updates it when the container's CPU limit changes. The pool's pacer
// behaves differently with one processor than with more, and it learns the
// value from a cache (internal/gomaxprocs), so a change can land between any
// two of its steps. A plan's procs schedule changes GOMAXPROCS at points during
// the plan's run, between one processor and the value the test started with,
// and has the cache see each change at once.

// ProcsConfig controls a plan's procs schedule. Prob is the chance a plan has
// one; Count is how many changes it makes; Delay is the wait before each.
type ProcsConfig struct {
	Prob  float64
	Count BiasedIntConfig
	Delay BiasedDurationConfig
}

//nolint:mnd // default configuration
var defaultProcsConfig = ProcsConfig{
	Prob:  0.25,
	Count: BiasedIntConfig{Min: 1, Med: 2, Max: 6},
	Delay: BiasedDurationConfig{Min: 0, Med: 2 * time.Millisecond, Max: 20 * time.Millisecond},
}

// ProcsChange is one step of a procs schedule: after Delay, set GOMAXPROCS to
// one processor (One) or back to the starting value.
type ProcsChange struct {
	Delay time.Duration
	One   bool
}

func (c ProcsChange) String() string {
	if c.One {
		return fmt.Sprintf("+%v→1", c.Delay)
	}
	return fmt.Sprintf("+%v→base", c.Delay)
}

// drawProcs draws a top-level plan's procs schedule, nil for none.
func drawProcs(r *Rand, pc *ProcsConfig) []ProcsChange {
	if !(BiasedBoolConfig{Probability: pc.Prob}).Draw(r) {
		return nil
	}
	n := pc.Count.Draw(r)
	changes := make([]ProcsChange, n)
	for i := range changes {
		changes[i] = ProcsChange{Delay: pc.Delay.Draw(r), One: r.IntRange(0, 1) == 0}
	}
	return changes
}

// baseProcs is GOMAXPROCS as the test found it, the value schedules return to.
var baseProcs = sync.OnceValue(func() int { return runtime.GOMAXPROCS(0) })

func setProcs(n int) {
	runtime.GOMAXPROCS(n)
	gomaxprocs.Refresh()
}

// runProcs applies the plan's procs schedule on its own goroutine until it ends
// or the returned stop is called; stop waits for it and restores the base value.
func runProcs(ctx context.Context, schedule []ProcsChange) (stop func()) {
	if len(schedule) == 0 {
		return func() {}
	}
	base := baseProcs()
	ctx, cancel := context.WithCancel(ctx)
	var done sync.WaitGroup
	done.Add(1)
	go func() {
		defer done.Done()
		timer := timerp.Get()
		defer timerp.Put(timer)
		for _, change := range schedule {
			timerp.Reset(timer, change.Delay)
			select {
			case <-timer.C:
			case <-ctx.Done():
				return
			}
			if change.One {
				setProcs(1)
			} else {
				setProcs(base)
			}
		}
	}()
	return func() {
		cancel()
		done.Wait()
		setProcs(base)
	}
}
