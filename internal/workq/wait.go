// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package workq

import (
	"context"
	"time"

	"github.com/petenewcomb/streampool/internal/omnipool"
	"github.com/petenewcomb/streampool/internal/trace"

	"github.com/petenewcomb/streampool/internal/rdvq"
)

type Waiters[N Notification] = rdvq.Waiters[N]
type Notifier[N Notification] = rdvq.Notifier[N]

type BlockFunc[N Notification] func(ctx context.Context, deadline time.Time, waiters *Waiters[N],
	confirmWaitFn func() bool) error

type WaitBehavior[N Notification] struct {
	BlockBehavior[N]
	ShouldWait func() bool
}

func ExecuteOrWait[N Notification](ctx context.Context, ex Execution[N], deadline time.Time, notifier *Notifier[N],
	behavior WaitBehavior[N], workFn WorkFunc[N]) error {
	traceRegion := "workq.ExecuteOrWait"
	defer trace.StartRegion(ctx, traceRegion).End()

	var blockFn BlockFunc[N]

	bc := omnipool.For[blockConfirmer[N]]().Get()
	defer omnipool.For[blockConfirmer[N]]().Release(bc)
	bc.behavior = behavior
	bc.ex = ex

	for behavior.ShouldWait() {

		if !ex.ShouldBlockOrPostpone() {
			return nil
		}

		blockFn = behavior.ShouldBlock(ctx)
		if blockFn == nil {
			ex.Listener.AddTo(&notifier.Listeners)

			// Recheck condition in case it changed before the planting could
			// receive a wake.
			if !behavior.ShouldWait() {
				break
			}

			// Return now without executing the wrapped work function and
			// expect to be called again later (e.g., after a wake via the
			// planted relay)
			Census.PostponeGovernor.Add(1)
			return nil
		}

		// Blocking path
		if err := blockFn(ctx, deadline, &notifier.Waiters, bc.confirmFn); err != nil {
			trace.Logf(ctx, traceRegion, "returning error from blockFn: %v", err)
			return err
		}
	}

	return workFn(ctx, ex)
}

type blockConfirmer[N Notification] struct {
	behavior       WaitBehavior[N]
	blockingCalled bool
	ex             Execution[N]

	confirmFn func() bool // avoid reallocating closure
}

func (c *blockConfirmer[N]) Init() {
	c.confirmFn = c.confirm
}

func (c *blockConfirmer[N]) Reset() {
	*c = blockConfirmer[N]{
		confirmFn: c.confirmFn,
	}
}

func (c *blockConfirmer[N]) confirm() bool {
	if !c.behavior.ShouldWait() {
		return false
	}
	if !c.blockingCalled {
		c.blockingCalled = true
		c.ex.Blocking()
	}
	return true
}
