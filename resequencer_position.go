// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"math"
	"time"
)

// Position says where a value of a [Resequencer] is in its sequence.
type Position struct {
	// Seq is the sequence number of the value.
	Seq uint64
	// Next is the number that the sequence has reached: one more than the highest that
	// was delivered before, or the start value.
	Next uint64
}

// Late reports whether the sequence had passed the number already. Another value with the
// same number may have been delivered, or the number was missing when the sequence went on.
func (p Position) Late() bool { return p.Seq < p.Next }

// Missing returns how many numbers right before this one have been skipped.
func (p Position) Missing() uint64 { return p.Seq - min(p.Seq, p.Next) }

// Range says where a value of a [RangeResequencer] is in its sequence.
type Range struct {
	// Offset and Length are those of the value.
	Offset, Length uint64
	// Next is the offset that the sequence has reached: the highest end of the ranges
	// that were delivered before, or the start value.
	Next uint64
}

// Late reports whether the sequence had passed the offset already. The rest of the range
// may still be new; see [Range.Overlap].
func (r Range) Late() bool { return r.Offset < r.Next }

// Missing returns the length of the gap right before this range.
func (r Range) Missing() uint64 { return r.Offset - min(r.Offset, r.Next) }

// Overlap returns how much of the range, from its beginning, the sequence had passed
// already. It is at most Length. If the sequence went on past a gap, that part may have
// been missing and not delivered.
func (r Range) Overlap() uint64 { return min(r.Next-min(r.Offset, r.Next), r.Length) }

func (r Range) end() uint64 {
	if r.Length > math.MaxUint64-r.Offset {
		return math.MaxUint64
	}
	return r.Offset + r.Length
}

// ResequencerHandler is what a [Resequencer] delivers to.
type ResequencerHandler[T any] interface {
	// Handle takes the value at a position, with the error that was submitted with it. If
	// it returns an error, it has not taken the value; see [Resequencer].
	Handle(ctx context.Context, at Position, value T, err error) error
}

// ResequencerHandlerFunc is a function as a [ResequencerHandler].
type ResequencerHandlerFunc[T any] func(ctx context.Context, at Position, value T, err error) error

// Handle implements [ResequencerHandler].
func (f ResequencerHandlerFunc[T]) Handle(ctx context.Context, at Position, value T, err error) error {
	return f(ctx, at, value, err)
}

// RangeResequencerHandler is what a [RangeResequencer] delivers to.
type RangeResequencerHandler[T any] interface {
	// Handle is as that of [ResequencerHandler].
	Handle(ctx context.Context, at Range, value T, err error) error
}

// RangeResequencerHandlerFunc is a function as a [RangeResequencerHandler].
type RangeResequencerHandlerFunc[T any] func(ctx context.Context, at Range, value T, err error) error

// Handle implements [RangeResequencerHandler].
func (f RangeResequencerHandlerFunc[T]) Handle(ctx context.Context, at Range, value T, err error) error {
	return f(ctx, at, value, err)
}

// MaxDelay is an option of resequencers: once a value has waited for d, the sequence goes
// on past the gaps before it. The values below it are delivered first, even if they have
// waited less. It can take longer than d, while the handler or a flush of the wave is
// running. It does not go past a value that the handler has not taken. It panics if d is
// not positive.
func MaxDelay(d time.Duration) ResequencerOption {
	if d <= 0 {
		panic("streampool: MaxDelay needs a positive duration")
	}
	return maxDelay(d)
}

type maxDelay time.Duration

func (maxDelay) isResequencerOption() {}

// MaxPending is an option of resequencers: at most n values wait for a missing one. When
// there is one more, the sequence goes on past the gap to the lowest that waits. For a
// [RangeResequencer] it counts values, not their lengths. More than n can wait behind a
// value that the handler has not taken. It panics if n is not positive.
func MaxPending(n int) ResequencerOption {
	if n <= 0 {
		panic("streampool: MaxPending needs a positive number")
	}
	return maxPending(n)
}

type maxPending int

func (maxPending) isResequencerOption() {}
