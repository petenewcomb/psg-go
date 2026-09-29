// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package execpool

import (
	"context"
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

// TestExecutor_ClaimWaitsBeforeTheSend: a delivery to a parked worker waits for the pacer
// after it has claimed the worker and before the worker has the task, once per delivery.
func TestExecutor_ClaimWaitsBeforeTheSend(t *testing.T) {
	chk := require.New(t)
	var spawns atomic.Int64
	x := NewExecutor(newEnvFactory(&spawns))

	var ran, claims atomic.Int32
	setHook(t, &claimHook, func() {
		claims.Add(1)
		chk.Zero(ran.Load(), "the claim waits before the worker has the task")
	})
	chk.NoError(x.PushBack(context.Background(), funcTask(func(env) { ran.Add(1) })))
	chk.Eventually(func() bool { return ran.Load() == 1 }, time.Second, time.Millisecond)
	chk.EqualValues(1, claims.Load())
}

// TestExecutor_WorkerSignalsBeforeRun: the worker a delivery makes runnable gives the
// delivery's start signal as soon as it receives it, before the task runs.
func TestExecutor_WorkerSignalsBeforeRun(t *testing.T) {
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

// TestExecutor_SpawnRechecksDemandAfterWaiting: a spawn waits for the pacer after the
// task is in the backlog; when an existing worker takes the task meanwhile, no worker
// is started for it.
func TestExecutor_SpawnRechecksDemandAfterWaiting(t *testing.T) {
	chk := require.New(t)
	var spawns atomic.Int64
	x := NewExecutor(newEnvFactory(&spawns))

	// One worker, busy. Once its task runs, the worker has established, so the hook below
	// sees only the spawn for the accepted task.
	running, release := make(chan struct{}), make(chan struct{})
	chk.NoError(x.PushBack(context.Background(), funcTask(func(env) {
		close(running)
		<-release
	})))
	<-running
	chk.EqualValues(1, spawns.Load())

	waiting := make(chan struct{})
	proceed := make(chan struct{})
	setHook(t, &spawnHook, func() {
		close(waiting)
		<-proceed
	})
	ran := make(chan struct{})
	accepted := make(chan struct{})
	go func() {
		x.Accept(funcTask(func(env) { close(ran) }))
		close(accepted)
	}()
	<-waiting // the task is in the backlog and its spawn waits for the pacer
	close(release)
	<-ran // the busy worker took the backlogged task
	var starts atomic.Int32
	setHook(t, &startHook, func(pacer.Start) { starts.Add(1) })
	close(proceed)
	<-accepted
	chk.Zero(starts.Load(), "no worker is started for demand that was met meanwhile")
}
