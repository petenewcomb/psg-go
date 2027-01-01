// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package otpsg

import (
	"github.com/petenewcomb/streampool"
)

// confirmingAccumulator is a decorated accumulator whose inner one is asked before a
// flush at a deadline.
type confirmingAccumulator[T any] struct {
	streampool.Accumulator[T]
	streampool.FlushConfirmer
}

// forwardConfirm returns decorated, with the ConfirmFlush of inner if that has one.
func forwardConfirm[T any](inner, decorated streampool.Accumulator[T]) streampool.Accumulator[T] {
	if c, ok := inner.(streampool.FlushConfirmer); ok {
		return confirmingAccumulator[T]{decorated, c}
	}
	return decorated
}
