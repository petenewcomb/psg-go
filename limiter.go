// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"fmt"
	"math"
	"sync/atomic"

	"github.com/petenewcomb/streampool/internal/omnipool"
	"github.com/petenewcomb/streampool/internal/permits"
	"github.com/petenewcomb/streampool/internal/wavestate"
	"github.com/petenewcomb/streampool/internal/workq"
)

// Limiter is the user-facing concurrency-control primitive. Limiters are
// bound to a launcher via [Launcher.WithLimits]; the op's
// dispatch pipeline acquires a permit before the work runs and releases
// it when the work completes.
//
// A limiter models a resource a body uses WHILE IT EXECUTES — a connection,
// a CPU-heavy step, a downstream service's concurrency — carried by
// launcher tasks. Funnels and skimmers add no concurrency, so they have none of
// their own: an accumulator or a skim handler launches a task for what needs one. An
// accumulate runs in its submit, so the permits of a task that submits cover it. A
// limiter does not
// model a resource that lives on ALONG A FLOW,
// such as the memory a value occupies from the body that produced it,
// through the queue it waits in, to the body that consumes it: permits are
// released when a body ends, so a queued value is never covered by one. Bound
// that with backpressure on intake, not with a limiter.
//
// "While it executes" excludes the framework's own waits. A body that waits in a
// drain or a submit holds no permits meanwhile, and reclaims them before it
// continues. The skim handlers that it runs in such a call are part of its
// execution: it holds its permits while they run, so they cover what a handler
// uses. If the
// body's context is shared across goroutines, the permits are released at
// the first such wait and reclaimed after the last, so the body's other
// goroutines run unpermitted in between. The concurrency bound is exact for
// a body whose goroutines are all inside such a wait whenever one of them is.
//
// Limiters are values, but the underlying state is shared by reference: copying a
// Limiter does not duplicate its permits. Sharing the same Limiter across multiple ops
// makes them compete for the same pool of permits.
//
// In v0.x the internal contract is closed — Limiter is a sealed type constructed only
// via framework functions ([NewSemaphore], later NewRateLimit, etc.). This keeps the
// framework free to evolve the acquire/notify machinery without breaking users. Custom
// concurrency logic that doesn't fit the built-ins should live inside the user's Task or
// Accumulator body, calling whatever blocking primitive is appropriate.
type Limiter struct {
	// pool is the permit-core allocation boundary for this Limiter (one Pool per
	// Limiter, shared by reference across copies). Each Wave that an op bound to this
	// Limiter dispatches into lazily creates a per-wave Cache drawing on this Pool (the
	// C_W^L forest); a body acquires its permit from that cache. nil only on the zero
	// (unlimited) Limiter.
	pool *permits.Pool
}

// SetMaxConcurrency adjusts the maximum number of simultaneously-held
// permits on a [Semaphore]-backed Limiter. Use n < 0 for unlimited.
// Panics if l is not Semaphore-backed.
//
// Raising the limit immediately unblocks waiters up to the new ceiling;
// lowering it lets in-flight work drain naturally — no permits are
// revoked.
func SetMaxConcurrency(l Limiter, n int) {
	if l.pool == nil {
		panic("SetMaxConcurrency: Limiter is not Semaphore-backed")
	}
	sem, ok := l.pool.Resource().(*semaphoreResource)
	if !ok {
		panic("SetMaxConcurrency: Limiter is not Semaphore-backed")
	}
	sem.setMaxConcurrency(n)
}

// NewSemaphore returns a Limiter that grants at most n simultaneous
// permits. Use n < 0 for unlimited; n == 0 blocks all dispatches.
//
// Share one Limiter across ops for a collective cap; pass several to a
// single op's [WithLimits] for AND-composition (admitted jointly in a
// global order, deadlock-free).
//
//nolint:contextcheck // permits.NewPool.Init uses background context for tracing only
func NewSemaphore(n int) Limiter {
	if n < -1 {
		panic(fmt.Sprintf("max concurrency %d is less than minimum allowed value of -1", n))
	}
	if n > math.MaxInt32 {
		panic(fmt.Sprintf("max concurrency %d exceeds maximum allowed value of %d", n, math.MaxInt32))
	}
	r := &semaphoreResource{}
	r.maxConcurrency.Store(int32(n))
	p := permits.NewPool(r)
	// A capacity raise (SetMaxConcurrency) frees capacity at the Resource without
	// any cache returning a permit: a capacity event. A multi-unit raise needs no
	// herd — the cascade rule admits claimants one per delivery until a miss.
	r.capacityChangedFn = p.NotifyCapacity
	return Limiter{pool: p}
}

// semaphoreResource is the in-flight-counter-backed concurrency [permits.Resource]:
// maxConcurrency==-1 means unlimited; ==0 blocks everything; >0 caps to that many
// concurrent permits. Pure accounting — wakeups belong to the owning permits.Pool.
type semaphoreResource struct {
	maxConcurrency    atomic.Int32
	inFlight          wavestate.InFlightCounter
	capacityChangedFn func() // mints into the pool notifier when the ceiling is raised
}

// TryAcquireUpTo and Release implement [permits.HoldableResource]. n is the
// weight; the draw commits min(free, n) in one atomic step (AddUpTo), per the
// interface's single-draw contract — a partial draw is the caller's starting
// reservation balance, never a stranded remainder.
func (s *semaphoreResource) TryAcquireUpTo(n int) int {
	limit := s.maxConcurrency.Load()
	switch {
	case limit < 0:
		return s.inFlight.AddUpTo(n, math.MaxInt)
	case limit == 0:
		return 0
	default:
		return s.inFlight.AddUpTo(n, int(limit))
	}
}

func (s *semaphoreResource) Release(n int) {
	for range n {
		s.inFlight.Decrement()
	}
}

// CheckedOut implements [permits.HoldableResource]: the in-flight count.
func (s *semaphoreResource) CheckedOut() int {
	return s.inFlight.Count()
}

// Discount implements [permits.DiscountingResource]: the pool has proven the
// front party's shortfall unservable from anything inside the system. For
// every ask the answer is wait — the party keeps waiting, re-driven by a
// release or a SetMaxConcurrency raise; there is no commitment and nothing
// to remember. A plain semaphore never refuses: it is not weight-capable, so
// no demand can be permanently oversized, and a zero ceiling (paused)
// blocks every dispatch until raised — the zero-blocks-all contract.
func (s *semaphoreResource) Discount(int, int) (int, error) {
	return 0, nil
}

func (s *semaphoreResource) setMaxConcurrency(limit int) {
	if limit < -1 {
		panic(fmt.Sprintf("max concurrency %d is less than minimum allowed value of -1", limit))
	}
	if limit > math.MaxInt32 {
		panic(fmt.Sprintf("max concurrency %d exceeds maximum allowed value of %d", limit, math.MaxInt32))
	}
	s.maxConcurrency.Store(int32(limit))
	// Wake parked managers/executors to re-check against the new ceiling. A raise lets
	// some in; a lowering wakes them to a still-full check (a harmless re-park). No
	// permits are revoked — in-flight work drains naturally.
	if s.capacityChangedFn != nil {
		s.capacityChangedFn()
	}
}

// limiterScatterWork gates an inner workq.Work behind a Limiter permit. It drives the
// handle only through the gate phase (acquire, and release-for-retry when the gated work
// can't start); the handle's lifecycle — release at body completion, recycle — is owned
// by the taskWork the handle travels with across the queue hand-off.
type limiterScatterWork struct {
	workq.Work
	wave *waveImpl
	h    *heldPermit
}

func newLimiterScatterWork(wv *waveImpl, inner workq.Work, h *heldPermit) *limiterScatterWork {
	wk := limiterScatterWorkPool.Get()
	wk.Work = inner
	wk.wave = wv
	wk.h = h
	return wk
}

func (wk *limiterScatterWork) Execute(ctx context.Context, ex workq.Execution) error {
	held, err := wk.h.acquireJoint(ctx, ex, wk.wave)
	if err != nil || !held {
		return err
	}
	err = wk.Work.Execute(ctx, ex)
	if err == nil && !ex.Started() {
		// The hand-off never refuses (the executor is a backlog): a
		// gate-ready admission starts or errors, and a third outcome would
		// leave drawn permits waiting for nobody.
		panic("streampool: a gate-ready admission neither started nor errored")
	}
	return err
}

func (wk *limiterScatterWork) Free() {
	wk.Work.Free()
	// wk.h is owned by the taskWork (released and recycled in taskWork.Free); just
	// drop the reference via the pool's zeroing Put.
	limiterScatterWorkPool.Release(wk)
}

var limiterScatterWorkPool = omnipool.For[limiterScatterWork]()
