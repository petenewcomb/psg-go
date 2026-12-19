// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/petenewcomb/streampool/internal/omnipool"
)

// TestPoolScope_ListedWaveKeepsDefaultWave: the default wave is not recycled while
// a listed wave that is not done can still drive it to Done, whatever else has
// dropped it.
func TestPoolScope_ListedWaveKeepsDefaultWave(t *testing.T) {
	ctx := context.Background()
	ps := poolScopePool.Get()
	ps.ctx, ps.cancel = context.WithCancelCause(ctx)
	defer ps.cancel(nil)
	_, meta := ps.open(ctx)
	defaultWave := omnipool.NewWeakRef(ps.defaultWave)

	wv := ps.newWave()
	wv.state.IncrementWork() // a work item in flight, as poolWork.Init does
	wv.AddRef()

	ps.closeAll()
	ps.close(meta) // what WithPool does once its drain returns
	dw, ok := defaultWave.Get()
	require.True(t, ok, "the default wave was recycled under a wave that is not done")
	assert.False(t, dw.state.IsDone())
	wavePool.Release(dw)

	wv.state.DecrementWork() // the listed wave's Done, and the default wave's in it
	wavePool.Release(wv)
	_, ok = defaultWave.Get()
	assert.False(t, ok, "the default wave is recycled after the last wave's Done")
}
