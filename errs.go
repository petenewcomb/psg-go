// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"github.com/petenewcomb/streampool/internal/cerr"
	"github.com/petenewcomb/streampool/internal/ctxpool"
)

// ErrTerminated says that a user function ended by a panic or [runtime.Goexit]
// and so returned nothing. The text of an error that wraps it names the function:
//
//   - The Handle method of a launcher's [Handler], an [Accumulator]'s Accumulate or
//     Flush, or an [AccumulatorFactory]'s NewAccumulator: a drain returns it in
//     place of the function's own error. After a panic in a body the process
//     usually ends first.
//   - The function given to [WithPool], or a handler that WithPool ran: it is the
//     cause with which the pool's ctx is then cancelled, and what a submit into the
//     pool returns.
const ErrTerminated = cerr.Error("terminated by a panic or runtime.Goexit")

// terminatedError is an ErrTerminated of the function that it names.
type terminatedError string

const (
	errHandleTerminated         terminatedError = "Handle"
	errAccumulateTerminated     terminatedError = "Accumulate"
	errFlushTerminated          terminatedError = "Flush"
	errConfirmFlushTerminated   terminatedError = "ConfirmFlush"
	errNewAccumulatorTerminated terminatedError = "NewAccumulator"
	errPoolTerminated           terminatedError = "WithPool"
)

func (e terminatedError) Error() string { return string(e) + ": " + ErrTerminated.Error() }
func (e terminatedError) Unwrap() error { return ErrTerminated }

// ErrNewAccumulatorReturnedNil says that an [AccumulatorFactory] returned nil.
const ErrNewAccumulatorReturnedNil = cerr.Error("NewAccumulator returned nil")

// ErrWaveDone says that a submit or a [Wave.Pin] came after its wave was done.
const ErrWaveDone = cerr.Error("wave done")

// ErrWeightExceedsCapacity is the per-unit refusal a weighted limiter
// ([NewWeightedSemaphore]) returns when a demand's weight is permanently larger than the
// limiter's (nonzero) ceiling — infeasible at any point, so the framework fails the
// dispatch rather than waiting forever. Wrapped with the offending weight and capacity;
// match with errors.Is. A PAUSED weighted limiter (ceiling 0) waits instead, since a
// raise can admit the demand.
const ErrWeightExceedsCapacity = cerr.Error("weight exceeds semaphore capacity")

// ErrExtentEnded says that a context from the framework was used after its extent: the
// call of the body or handler that received it, the call of the function given to
// [WithPool] or [WithFlow], or the time from [PinFlow] to [UnpinFlow]. It is the
// cancellation cause ([context.Cause]) of such a context, and what a submit with it
// returns. Neither is certain: the context can still look valid, or act as another
// body's context. With the race detector, a submit always returns it. A context that
// must stay valid for longer needs [PinFlow] or [HoldFlow].
const ErrExtentEnded = ctxpool.ErrExtentEnded
