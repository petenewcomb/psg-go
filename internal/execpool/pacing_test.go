// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package execpool

import (
	"context"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/petenewcomb/streampool/internal/pacer"
	"github.com/stretchr/testify/require"
)

func setHook[F any](tb testing.TB, hook *atomic.Pointer[F], fn F) {
	tb.Helper()
	hook.Store(&fn)
	tb.Cleanup(func() { hook.Store(nil) })
}

// TestExecutor_CallWaitsOnceHoldingNoWorker: a hand-off call waits for the pacer once, before
// its first attempt, and holds no worker while it waits: a second call that hands over
// meanwhile reaches the parked worker, and no worker is spawned for it.
func TestExecutor_CallWaitsOnceHoldingNoWorker(t *testing.T) {
	chk := require.New(t)
	var spawns atomic.Int64
	x := NewExecutor(newEnvFactory(&spawns))

	// A worker that has run a task and parked again.
	done := make(chan struct{})
	chk.NoError(x.PushBack(context.Background(), funcTask(func(env) { close(done) })))
	<-done
	time.Sleep(20 * time.Millisecond) // let the worker park

	var calls atomic.Int32
	hold := make(chan struct{})
	setHook(t, &callHook, func() {
		if calls.Add(1) != 1 {
			return
		}
		before := spawns.Load()
		ran := make(chan struct{})
		x.Accept(funcTask(func(env) {
			close(ran)
			<-hold // busy until the first call has handed over, so the first call spawns
		}))
		select {
		case <-ran:
		case <-time.After(time.Second):
			chk.Fail("the second task did not run")
		}
		chk.Equal(before, spawns.Load(), "the parked worker ran it: the waiting call held no worker")
	})
	first := make(chan struct{})
	x.Accept(funcTask(func(env) { close(first) }))
	close(hold)
	<-first
	chk.EqualValues(2, calls.Load(), "each call waits once, its spawn included")
}

// TestExecutor_WorkerSignalsBeforeRun: the worker a delivery makes runnable gives the
// delivery's start signal as soon as it receives it, before the task runs.
func TestExecutor_WorkerSignalsBeforeRun(t *testing.T) {
	if runtime.GOMAXPROCS(0) == 1 {
		t.Skip("one processor: starts are not tracked")
	}
	chk := require.New(t)
	var spawns atomic.Int64
	x := NewExecutor(newEnvFactory(&spawns))

	var last atomic.Pointer[pacer.Start]
	setHook(t, &startHook, func(s pacer.Start) { last.Store(&s) })
	signaled := make(chan bool, 1)
	chk.NoError(x.PushBack(context.Background(), funcTask(func(env) {
		signaled <- len(*last.Load()) == 1
	})))
	chk.True(<-signaled, "the delivery's start is signaled before the task runs")
}

// TestExecutor_EstablishSpawnRechecksDemandAfterWaiting: a new worker that establishes while
// unmet demand remains spawns a successor only after waiting for the pacer, and starts
// nothing if the demand was met meanwhile.
func TestExecutor_EstablishSpawnRechecksDemandAfterWaiting(t *testing.T) {
	chk := require.New(t)
	var spawns atomic.Int64
	x := NewExecutor(newEnvFactory(&spawns))

	// One worker, busy. It takes its task from the backlog, which meets the task's demand
	// before it establishes, so its establishing spawns nothing.
	running, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	x.Accept(funcTask(func(env) {
		close(running)
		<-release
	}))
	<-running
	chk.EqualValues(1, spawns.Load())

	// A backlogged task spawns a worker, held at its start. Demand that another hand-off
	// left — a producer parked as demand — remains when the new worker establishes. (A
	// second backlogged task cannot stand in for it: its hand-off waits for the first
	// task to start.)
	spawning, spawnGo := make(chan struct{}), make(chan struct{})
	var starts atomic.Int32
	setHook(t, &startHook, func(pacer.Start) {
		if starts.Add(1) == 2 { // the first is the task's own; the second, its spawn's
			close(spawning)
			<-spawnGo
		}
	})
	waiting := make(chan struct{})
	proceed := make(chan struct{})
	setHook(t, &spawnHook, func() {
		close(waiting)
		<-proceed
	})
	ran2 := make(chan struct{})
	go x.Accept(funcTask(func(env) { close(ran2) }))
	<-spawning
	x.pool.RegisterUnmetDemand()
	close(spawnGo)
	select { // the new worker took the task and, establishing, waits to spawn for the rest
	case <-waiting:
	case <-time.After(time.Second):
		chk.FailNow("the establishing worker's spawn did not wait for the pacer")
	}
	x.pool.UnregisterUnmetDemand() // the demand is met meanwhile
	before := starts.Load()
	close(proceed) // the waiting spawn runs in the establishing worker, before its task
	<-ran2
	chk.Equal(before, starts.Load(), "no worker is started for demand that was met meanwhile")
	chk.EqualValues(2, spawns.Load())
}
