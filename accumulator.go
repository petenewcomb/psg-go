// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"time"
)

// AccumulatorFactory creates the accumulator instances of a [Funnel]. The framework
// calls [AccumulatorFactory.NewAccumulator] when a value comes and there is no instance
// for it: for the first value, after an instance has ended, and for a [NewMultiFunnel]
// also while all instances are in use. Calls can overlap.
//
// A factory has no Close. Every instance ends before its wave is done and is not touched
// after, so the owner can release what the instances share once the wave has drained.
type AccumulatorFactory[T any] interface {
	NewAccumulator() Accumulator[T]
}

// AccumulatorFactoryFunc[T] is the minimal function adapter that makes
// a bare `func() Accumulator[T]` satisfy [AccumulatorFactory].
type AccumulatorFactoryFunc[T any] func() Accumulator[T]

// NewAccumulator satisfies [AccumulatorFactory].
func (f AccumulatorFactoryFunc[T]) NewAccumulator() Accumulator[T] { return f() }

// NewAccumulatorFactory makes an [AccumulatorFactory] of a function. T is inferred
// from newAccumulator's return type.
func NewAccumulatorFactory[T any](newAccumulator func() Accumulator[T]) AccumulatorFactoryFunc[T] {
	return newAccumulator
}

// FlushPlan is what [Accumulator.Accumulate] returns to say when the instance
// flushes, if at all. Make one with [FlushAt], [FlushAtClose] or [Discard].
//
// The zero FlushPlan changes nothing: a deadline set by an earlier value stays, and
// an instance without one flushes when its wave closes. It is the value to return
// beside an error.
type FlushPlan struct {
	kind flushPlanKind
	at   time.Time
}

type flushPlanKind uint8

const (
	flushPlanKeep flushPlanKind = iota
	flushPlanAt
	flushPlanAtClose
	flushPlanDiscard
)

// FlushAt plans the instance's flush for t, or for when its wave closes, if that is
// earlier. It replaces an earlier plan. If t has passed, the flush runs as soon as
// its turn comes; the submit does not wait for it, and the instance may take more
// values until then.
func FlushAt(t time.Time) FlushPlan { return FlushPlan{kind: flushPlanAt, at: t} }

// FlushAtClose plans the instance's flush for when its wave closes, and drops a
// deadline that an earlier value set.
func FlushAtClose() FlushPlan { return FlushPlan{kind: flushPlanAtClose} }

// Discard ends the instance: Flush is not called, and the next value goes to another
// instance. An accumulator returns it after it has passed its state on by itself.
func Discard() FlushPlan { return FlushPlan{kind: flushPlanDiscard} }

// Accumulator is an instance of a [Funnel]: it takes in values one at a time and keeps
// state of its own, for which it needs no lock. It passes on what it makes of them by
// submitting to other ops, from Accumulate or Flush. It ends by its Flush, or by
// returning [Discard], and is not used after.
//
// An error returned from Accumulate or Flush goes to the wave's drain ([Wave.Drain]).
// An error that is meant for another op goes there by SubmitErr.
//
// An accumulator may also have the method of [FlushConfirmer].
type Accumulator[T any] interface {
	// Accumulate takes in one value, paired with an upstream error that may be nil,
	// and says when the instance flushes. An error that it returns does not end the
	// instance.
	//
	// It runs on the goroutine that submits the value, before the submit returns,
	// except for a value submitted while the instance is in use from an accumulator, a
	// flush or a skim handler: that is left in a list and runs later. A wait in it
	// keeps the instance, so for a [NewFunnel] it holds up the whole funnel.
	//
	// ctx shows the flow of the current value, with what [Funnel.Partition] added in
	// front. What is submitted with it carries the flow that Flush sees.
	//
	// The follow-ups of the values' tags wait until the instance ends. So an accumulator
	// that passes on its results here should end the instance each time, with [Discard]:
	// one that goes on holds up the follow-ups of all values that it ever took in.
	//
	// If it panics or calls runtime.Goexit, the instance ends without a Flush, the
	// wave's drain gets [ErrTerminated], and the panic goes on through the submit.
	Accumulate(ctx context.Context, value T, err error) (FlushPlan, error)

	// Flush ends the instance, at its deadline or when the wave closes. It never runs
	// on the goroutine of a submit, and the flushes of a wave run one after the other,
	// so a slow one delays the others.
	//
	// ctx continues that of the accumulate that set the plan in effect, or of the
	// instance's first, with its values and its cancellation: Flush is called also if
	// that was cancelled. ctx shows the flow around [WithPool], what [Funnel.Partition]
	// added, and the tags of all values taken in, but none of their flow values.
	Flush(ctx context.Context) error
}

// FuncAccumulator implements [Accumulator] using function fields.
// Convenient for the common case where state lives in a closure
// shared between the two functions. FlushFn is optional; if nil,
// Flush is a no-op.
type FuncAccumulator[T any] struct {
	AccumulateFn func(ctx context.Context, value T, err error) (FlushPlan, error)
	FlushFn      func(ctx context.Context) error
}

// Accumulate calls the AccumulateFn field with the provided
// arguments.
func (a FuncAccumulator[T]) Accumulate(ctx context.Context, value T, err error) (FlushPlan, error) {
	return a.AccumulateFn(ctx, value, err)
}

// Flush calls the FlushFn field; nil FlushFn is a no-op.
func (a FuncAccumulator[T]) Flush(ctx context.Context) error {
	if a.FlushFn == nil {
		return nil
	}
	return a.FlushFn(ctx)
}

// NewAccumulator is the type-inference-friendly constructor for a
// closure-based Accumulator. T is inferred from the accumulate
// closure's signature, sparing the user the [T] annotation. Pass
// nil for flush if the accumulator doesn't need a final flush.
// Returns the concrete [FuncAccumulator][T] (which satisfies
// [Accumulator][T]); callers who want struct-level access keep it,
// and callers who treat the result as an Accumulator interface get
// that automatically via structural typing.
func NewAccumulator[T any](
	accumulate func(ctx context.Context, value T, err error) (FlushPlan, error),
	flush func(ctx context.Context) error,
) FuncAccumulator[T] {
	return FuncAccumulator[T]{AccumulateFn: accumulate, FlushFn: flush}
}

// ErrAccumulator is the err-only case of [Accumulator] — alias
// for [Accumulator][struct{}], named for intent. Typically the
// return type of a factory closure that creates err-receiving
// accumulators (often via [NewErrAccumulator]).
type ErrAccumulator = Accumulator[struct{}]

// ErrAccumulatorFactory is the err-only case of
// [AccumulatorFactory] — alias for [AccumulatorFactory][struct{}],
// named for intent. Typically [NewAccumulatorFactory] with a
// [NewErrAccumulator] inside the factory closure.
type ErrAccumulatorFactory = AccumulatorFactory[struct{}]

// FuncErrAccumulator is the err-only adapter for
// [Accumulator][struct{}] — receives only the upstream err on each
// Accumulate call, without a value parameter. Saves the framework
// adding a signature-adapter closure when the user's body doesn't
// care about the void value.
type FuncErrAccumulator struct {
	AccumulateFn func(ctx context.Context, err error) (FlushPlan, error)
	FlushFn      func(ctx context.Context) error
}

// Accumulate satisfies [Accumulator][struct{}]; delegates to
// AccumulateFn, dropping the void value parameter.
func (a FuncErrAccumulator) Accumulate(ctx context.Context, _ struct{}, err error) (FlushPlan, error) {
	return a.AccumulateFn(ctx, err)
}

// Flush satisfies [Accumulator][struct{}]; calls FlushFn if non-nil,
// otherwise no-op.
func (a FuncErrAccumulator) Flush(ctx context.Context) error {
	if a.FlushFn == nil {
		return nil
	}
	return a.FlushFn(ctx)
}

// NewErrAccumulator is the convenience constructor for a closure-
// based err-receiving accumulator. Pass nil for flush if the
// accumulator doesn't need a final flush.
func NewErrAccumulator(
	accumulate func(ctx context.Context, err error) (FlushPlan, error),
	flush func(ctx context.Context) error,
) FuncErrAccumulator {
	return FuncErrAccumulator{AccumulateFn: accumulate, FlushFn: flush}
}
