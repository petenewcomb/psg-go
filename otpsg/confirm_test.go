// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package otpsg_test

import (
	"context"
	"testing"

	"github.com/petenewcomb/streampool"
	"github.com/petenewcomb/streampool/otpsg"
	"github.com/stretchr/testify/require"
)

type confirming struct {
	streampool.FuncAccumulator[int]
}

func (confirming) ConfirmFlush(context.Context) streampool.FlushPlan { return streampool.Discard() }

func TestInstrumentedFunnel_ConfirmFlush(t *testing.T) {
	instrument := func(inner streampool.Accumulator[int]) streampool.Accumulator[int] {
		return otpsg.InstrumentedFunnel("acc", "flush", streampool.NewAccumulatorFactory(
			func() streampool.Accumulator[int] { return inner })).NewAccumulator()
	}
	_, ok := instrument(streampool.FuncAccumulator[int]{}).(streampool.FlushConfirmer)
	require.False(t, ok, "it is not asked")
	c, ok := instrument(confirming{}).(streampool.FlushConfirmer)
	require.True(t, ok)
	require.Equal(t, streampool.Discard(), c.ConfirmFlush(context.Background()))
}
