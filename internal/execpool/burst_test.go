// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package execpool

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// burstWorker takes one item at a time and hands a task for it to an executor: it waits for
// the pacer with the item in hand, as a scheduler worker does.
type burstWorker struct {
	pool  *Pool[*burstWorker]
	items <-chan struct{}
	x     *Executor[env]
	ran   *sync.WaitGroup
}

func (w *burstWorker) Wait(_ context.Context, done <-chan struct{}, idle <-chan time.Time, establish func()) bool {
	select {
	case <-w.items:
	case <-idle:
		return false
	case <-done:
		return false
	}
	w.pool.UnregisterUnmetDemand()
	establish()
	w.x.Accept(funcTask(func(env) { w.ran.Done() }))
	return true
}

func (w *burstWorker) Work(context.Context)  {}
func (w *burstWorker) Close(context.Context) {}

// burstWorkers runs a burst of n items through a pool of burstWorkers with one processor
// and returns how many workers the pool made.
func burstWorkers(t *testing.T, n int) int64 {
	t.Helper()
	restoreProcs(t)
	setProcs(1)
	var execs, workers atomic.Int64
	x := NewExecutor(newEnvFactory(&execs))
	items := make(chan struct{}, n)
	var ran sync.WaitGroup
	ran.Add(n)
	var p *Pool[*burstWorker]
	p = NewPool(func() *burstWorker {
		workers.Add(1)
		return &burstWorker{pool: p, items: items, x: x, ran: &ran}
	})
	p.Acquire()
	for range n {
		p.RegisterUnmetDemand()
		items <- struct{}{}
	}
	ran.Wait()
	p.Release()
	p.Wait()
	x.Wait()
	return workers.Load()
}

// TestPool_BurstWithOneProcessorDoesNotSpawnForEachItem: a worker that waits for the pacer
// with its item is not answered with a new worker at once. A new worker's spawn of its
// successor waits for the pacer too, so the workers that wait get to take the next items.
func TestPool_BurstWithOneProcessorDoesNotSpawnForEachItem(t *testing.T) {
	const n = 2000
	workers := burstWorkers(t, n)
	t.Logf("%d items: %d workers", n, workers)
	require.Less(t, workers, int64(n/8))
}
