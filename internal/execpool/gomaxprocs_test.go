// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package execpool

import (
	"context"
	"math/rand"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/petenewcomb/streampool/internal/gomaxprocs"
	"github.com/petenewcomb/streampool/internal/pacer"
	"github.com/stretchr/testify/require"
)

// setProcs sets GOMAXPROCS and has the pacer see it at once.
func setProcs(n int) {
	runtime.GOMAXPROCS(n)
	gomaxprocs.Refresh()
}

func restoreProcs(tb testing.TB) {
	tb.Helper()
	before := runtime.GOMAXPROCS(0)
	tb.Cleanup(func() { setProcs(before) })
}

// runWithin fails the test unless the task submitted by submit runs within a second.
func runWithin(chk *require.Assertions, submit func(Task[env]), what string) {
	ran := make(chan struct{})
	submit(funcTask(func(env) { close(ran) }))
	select {
	case <-ran:
	case <-time.After(time.Second):
		chk.FailNow(what)
	}
}

// TestExecutor_StartsAcrossGOMAXPROCSChanges: a change of GOMAXPROCS between recording a
// start and its worker running leaves no waiter waiting for a start nobody gives. From
// more processors to one: the recorded start is still given, and a later waiter passes it.
// From one to more: the launch recorded no start, and its worker gives nothing.
func TestExecutor_StartsAcrossGOMAXPROCSChanges(t *testing.T) {
	chk := require.New(t)
	restoreProcs(t)
	n := max(2, runtime.GOMAXPROCS(0))
	setProcs(n)
	var spawns atomic.Int64
	x := NewExecutor(newEnvFactory(&spawns))

	// A worker that has run a task and parked again.
	runWithin(chk, x.Accept, "warm-up task")
	time.Sleep(20 * time.Millisecond)

	var flips atomic.Int32
	setHook(t, &startHook, func(s pacer.Start) {
		switch flips.Add(1) {
		case 1:
			chk.NotNil(s, "more processors: a start is recorded")
			setProcs(1)
		case 2:
			chk.Nil(s, "one processor: no start is recorded")
			setProcs(n)
		}
	})
	runWithin(chk, x.Accept, "a task whose start was recorded before the change to one")
	runWithin(chk, x.Accept, "a task at one processor")
	chk.GreaterOrEqual(flips.Load(), int32(2), "a backlogged hand-off records its own start and its spawn's")
	runWithin(chk, x.Accept, "a task after the change back")
	pushBack := func(tk Task[env]) { chk.NoError(x.PushBack(context.Background(), tk)) }
	runWithin(chk, pushBack, "a blocking hand-off after the changes")
}

// TestExecutor_GOMAXPROCSSoak: producers hand tasks over, blocking and not, while GOMAXPROCS
// changes between one and more at random intervals and the pacer sees each change by its
// own refresh; every task runs.
func TestExecutor_GOMAXPROCSSoak(t *testing.T) {
	if testing.Short() {
		t.Skip("soak")
	}
	chk := require.New(t)
	restoreProcs(t)
	n := max(2, runtime.NumCPU())
	var spawns atomic.Int64
	x := NewExecutor(newEnvFactory(&spawns))

	stop := make(chan struct{})
	var flipper sync.WaitGroup
	flipper.Add(1)
	go func() {
		defer flipper.Done()
		rng := rand.New(rand.NewSource(1)) //nolint:gosec // deterministic, non-crypto
		for procs := 1; ; procs = 1 + n - procs {
			runtime.GOMAXPROCS(procs)
			select {
			case <-stop:
				return
			case <-time.After(time.Duration(300+rng.Intn(400)) * time.Millisecond):
			}
		}
	}()

	var submitted, done atomic.Int64
	var producers sync.WaitGroup
	for p := range 4 {
		producers.Add(1)
		go func() {
			defer producers.Done()
			task := funcTask(func(env) {
				time.Sleep(10 * time.Microsecond)
				done.Add(1)
			})
			for {
				select {
				case <-stop:
					return
				default:
				}
				submitted.Add(1)
				if p%2 == 0 {
					chk.NoError(x.PushBack(context.Background(), task))
				} else {
					x.Accept(task)
				}
			}
		}()
	}
	time.Sleep(10 * time.Second)
	close(stop)
	producers.Wait()
	flipper.Wait()
	chk.Eventually(func() bool { return done.Load() == submitted.Load() }, 5*time.Second, 10*time.Millisecond,
		"every task runs")
}
