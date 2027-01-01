// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"time"
)

// Runner is the op that runs its handler on the caller's goroutine, in a new scope: Submit does
// what [Run] does, with the handler and the value in place of fn. So the context that
// the handler gets is the scope's top level, and Submit returns when all work in the scope is done.
//
// It has the methods of a [Launcher] for limits. A call then takes its permits before the
// handler starts, and keeps them until it returns. It has them whenever its goroutine runs user
// code, and lends them while it waits. Permits that the caller holds cover the call too, so
// a limiter can be used at both levels. If the call needs a permit that the caller does not
// hold, the caller lends its own, and the call takes all of them together.
//
// It has no In: a runner always opens its own scope.
//
// Thread-safety and copying are those of a Launcher.
type Runner[T any] struct {
	handler  Handler[T]
	bindings bindings[T]
	reg      *Regulator
	pc       uintptr
}

// NewRunner creates a Runner for handler. opts set its [Regulator]: by default that of this
// call's site; see [RegulatedBy] and [RegulatedAtCaller].
func NewRunner[T any](handler Handler[T], opts ...RegulationOption) Runner[T] {
	reg, pc := resolveSite(opts)
	return newRunner(handler, reg, pc)
}

func newRunner[T any](handler Handler[T], reg *Regulator, pc uintptr) Runner[T] {
	if handler == nil {
		panic("handler must be non-nil")
	}
	return Runner[T]{handler: handler, reg: reg, pc: pc}
}

// NewFnRunner creates a Runner from a function. Convenience wrapper for
// `NewRunner(NewHandler(handle))`.
func NewFnRunner[T any](
	handle func(ctx context.Context, value T, err error) error, opts ...RegulationOption,
) Runner[T] {
	reg, pc := resolveSite(opts)
	return newRunner(NewHandler(handle), reg, pc)
}

// TaskRunner is a [Runner] without a value, as [TaskLauncher] is a launcher without one.
type TaskRunner = Runner[struct{}]

// NewTaskRunner creates a Runner from a function without a value. Convenience wrapper for
// `NewRunner(NewTask(task))`.
func NewTaskRunner(task func(ctx context.Context) error, opts ...RegulationOption) TaskRunner {
	reg, pc := resolveSite(opts)
	return newRunner(NewTask(task), reg, pc)
}

// ErrRunner is a [Runner] that takes only errors, as [ErrLauncher] is such a launcher.
type ErrRunner = Runner[struct{}]

// NewErrRunner creates a Runner from a function that takes an error. Convenience wrapper for
// `NewRunner(NewErrHandler(handle))`.
func NewErrRunner(handle func(ctx context.Context, err error) error, opts ...RegulationOption) ErrRunner {
	reg, pc := resolveSite(opts)
	return newRunner(NewErrHandler(handle), reg, pc)
}

// WithLimits is [Launcher.WithLimits] for a runner.
func (r Runner[T]) WithLimits(limiters ...Limiter) Runner[T] {
	r.bindings = r.bindings.addLimiters(limiters...)
	return r
}

// WithWeightLimits is [Launcher.WithWeightLimits] for a runner.
func (r Runner[T]) WithWeightLimits(wls ...WeightLimiter[T]) Runner[T] {
	r.bindings = r.bindings.addWeightLimiters(wls...)
	return r
}

// WithLimiterSet is [Launcher.WithLimiterSet] for a runner.
func (r Runner[T]) WithLimiterSet(s LimiterSet) Runner[T] {
	r.bindings = r.bindings.addLimiterSet(s)
	return r
}

// WithWeightLimiterSet is [Launcher.WithWeightLimiterSet] for a runner.
func (r Runner[T]) WithWeightLimiterSet(s WeightLimiterSet[T]) Runner[T] {
	r.bindings = r.bindings.addWeightLimiterSet(s)
	return r
}

// PC is [Launcher.PC] for a runner.
func (r Runner[T]) PC() uintptr { return r.pc }

// Submit runs the handler with value. It returns what [Run] returns: the error of the handler,
// and those of other work in the scope. If ctx is cancelled while it waits to start, the
// handler does not run.
func (r Runner[T]) Submit(ctx context.Context, value T) error {
	return r.SubmitResult(ctx, value, nil)
}

// SubmitErr runs the handler with the zero value and err.
func (r Runner[T]) SubmitErr(ctx context.Context, err error) error {
	var zero T
	return r.SubmitResult(ctx, zero, err)
}

// SubmitResult runs the handler with value and err.
func (r Runner[T]) SubmitResult(ctx context.Context, value T, err error) error {
	_, rerr := r.TrySubmitResult(ctx, Forever, value, err)
	return rerr
}

// Run is Submit with the zero value, as [Launcher.Start] is for a launcher.
func (r Runner[T]) Run(ctx context.Context) error {
	var zero T
	return r.SubmitResult(ctx, zero, nil)
}

// TrySubmit is Submit that waits no longer than deadline for the handler to start (see
// [TryRun]), and for its permits. It reports whether the handler ran.
func (r Runner[T]) TrySubmit(ctx context.Context, deadline time.Time, value T) (bool, error) {
	return r.TrySubmitResult(ctx, deadline, value, nil)
}

// TrySubmitErr is SubmitErr that waits no longer than deadline.
func (r Runner[T]) TrySubmitErr(ctx context.Context, deadline time.Time, err error) (bool, error) {
	var zero T
	return r.TrySubmitResult(ctx, deadline, zero, err)
}

// TrySubmitResult is SubmitResult that waits no longer than deadline.
func (r Runner[T]) TrySubmitResult(ctx context.Context, deadline time.Time, value T, err error) (bool, error) {
	return run(ctx, deadline, func(ctx context.Context) error {
		return r.handler.Handle(ctx, value, err)
	}, r.reg, r.bindings.hold(value))
}

// TryRun is Run that waits no longer than deadline.
func (r Runner[T]) TryRun(ctx context.Context, deadline time.Time) (bool, error) {
	var zero T
	return r.TrySubmitResult(ctx, deadline, zero, nil)
}
