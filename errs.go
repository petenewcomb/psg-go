// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"github.com/petenewcomb/streampool/internal/cerr"
	"github.com/petenewcomb/streampool/internal/ctxpool"
)

const ErrTaskPanicked = cerr.Error("task panicked")
const ErrFunnelPanicked = cerr.Error("funnel panicked")
const ErrFunnelFlushPanicked = cerr.Error("funnel flush panicked")
const ErrFunnelFactoryPanicked = cerr.Error("funnel factory panicked")
const ErrFunnelFactoryReturnedNil = cerr.Error("funnel factory returned nil")
const ErrWaveDone = cerr.Error("wave done")

// ErrWeightExceedsCapacity is the per-unit refusal a weighted limiter
// ([NewWeightedSemaphore]) returns when a demand's weight is permanently larger than the
// limiter's (nonzero) ceiling — infeasible at any point, so the framework fails the
// dispatch rather than waiting forever. Wrapped with the offending weight and capacity;
// match with errors.Is. A PAUSED weighted limiter (ceiling 0) waits instead, since a
// raise can admit the demand.
const ErrWeightExceedsCapacity = cerr.Error("weight exceeds semaphore capacity")

// ErrExtentEnded is the cancellation cause ([context.Cause]) that a context from the
// framework can report when it is used after its extent: the call of the body or handler
// that received it, the call of the function passed to [WithPool] or [WithFlow], or the
// time from [PinFlow] to [UnpinFlow]. The report is not certain: such a context can
// instead act as an unrelated one. A context that must stay valid for longer needs
// [PinFlow] or [HoldFlow].
const ErrExtentEnded = ctxpool.ErrExtentEnded
