// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package workq

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/petenewcomb/streampool/internal/rdvq"
	"github.com/petenewcomb/streampool/internal/trace"
)

type Governor[N Notification] struct {
	upstream   rdvq.Notifier[N]
	downstream atomic.Int32

	upstreamShouldWaitFn func() bool // avoid reallocating closure
}

//nolint:contextcheck // background context used only for tracing
func (g *Governor[N]) Init() {
	traceRegion := "workq.Governor.Init"
	defer trace.StartRegion(context.Background(), traceRegion).End()
	trace.Logf(context.Background(), traceRegion, "Governor=%p, upstream=%p", g, &g.upstream)

	g.upstream.Init()
	g.upstreamShouldWaitFn = g.upstreamShouldWait
}

type BlockBehavior[N Notification] struct {
	ShouldBlock func(context.Context) BlockFunc[N]
}

func (g *Governor[N]) Execute(ctx context.Context, ex Execution[N], deadline time.Time,
	behavior BlockBehavior[N], workFn WorkFunc[N]) error {
	traceRegion := "workq.Governor.Execution"
	defer trace.StartRegion(ctx, traceRegion).End()
	wb := WaitBehavior[N]{
		BlockBehavior: behavior,
		ShouldWait:    g.upstreamShouldWaitFn,
	}
	return ExecuteOrWait(ctx, ex, deadline, &g.upstream, wb, workFn)
}

//nolint:contextcheck // background context used only for tracing
func (g *Governor[N]) upstreamShouldWait() bool {
	traceRegion := "workq.Governor.upstreamShouldWait"
	defer trace.StartRegion(context.Background(), traceRegion).End()

	downstream := g.downstream.Load()
	if downstream > 0 {
		if trace.IsEnabled() {
			trace.Logf(context.Background(), traceRegion,
				"Governor=%p has %d downstream waiters, applying backpressure",
				g, downstream)
		}
		return true
	}
	return false
}

type DownstreamWork[N Notification] struct {
	waiting *Governor[N]
}

//nolint:contextcheck // background context used only for tracing
func (dw *DownstreamWork[N]) Waiting(governor *Governor[N]) {
	traceRegion := "workq.DownstreamWork.Waiting"
	defer trace.StartRegion(context.Background(), traceRegion).End()
	if dw.waiting == nil {
		governor.incrementDownstream()
		dw.waiting = governor
	}
}

func (dw *DownstreamWork[N]) Close() {
	traceRegion := "workq.DownstreamWork.Close"
	defer trace.StartRegion(context.Background(), traceRegion).End()
	dw.release()
}

func (dw *DownstreamWork[N]) release() {
	governor := dw.waiting
	if governor != nil {
		dw.waiting = nil
		governor.decrementDownstream()
	}
}

//nolint:contextcheck // background context used only for tracing
func (g *Governor[N]) incrementDownstream() {
	traceRegion := "workq.Governor.incrementDownstream"
	downstream := g.downstream.Add(1)
	if trace.IsEnabled() {
		trace.Logf(context.Background(), traceRegion,
			"Governor=%p added downstream waiter, total now %d", g, downstream)
	}
}

//nolint:contextcheck // background context used only for tracing
func (g *Governor[N]) decrementDownstream() {
	traceRegion := "workq.Governor.decrementDownstream"
	newValue := g.downstream.Add(-1)
	if trace.IsEnabled() {
		trace.Logf(context.Background(), traceRegion,
			"Governor=%p removed downstream waiter, total now %d", g, newValue)
	}
	switch {
	case newValue < 0:
		panic("unbalanced decrement detected")
	case newValue == 0:
		Census.GovernorClears.Add(1)
		g.upstream.NotifyAll()
	case newValue%2 == 0:
		Census.GovernorGradual.Add(1)
		// This clause releases backpressure gradually rather than only all at
		// once, smoothing out governed work execution and thus reducing
		// resource demand spikes. Delivery of each partial-clearing event is
		// still full (unreserved-resource rule); the gradualness bounds how
		// often the events fire, not their fan-out.
		g.upstream.NotifyAll()
	}
}
