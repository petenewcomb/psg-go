// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"sync"
	"testing"

	"github.com/petenewcomb/streampool/internal/permits"
	"github.com/stretchr/testify/require"
)

// These tests build bare metas and assert account structure while
// everything is live; nothing here recycles, so no settlement is required.
// The classify arm that skips a closed entry inside an open anchor needs a
// departure to fabricate (an account settled while its body still runs) and
// binds its test when the departure paths go live with the engine cut.

func TestEnsureAccount_InstallsOwnAccount(t *testing.T) {
	chk := require.New(t)
	p := &permits.Pool{}
	m := &ctxMeta{}

	a := m.ensureAccount(p)
	chk.NotNil(a)
	chk.False(a.Closed())

	got, anchorClosed := m.accounts.Find(p)
	chk.False(anchorClosed)
	chk.Same(a, got)

	// The second need finds the same account rather than installing another.
	chk.Same(a, m.ensureAccount(p))
}

func TestEnsureAccount_AncestorsUntouched(t *testing.T) {
	chk := require.New(t)
	p := &permits.Pool{}
	top := &ctxMeta{}
	mid := &ctxMeta{parent: top}
	leaf := &ctxMeta{parent: mid}

	// An admission needs only its own per-pool account: structural need
	// never propagates up the dispatch ancestry.
	a := leaf.ensureAccount(p)
	chk.NotNil(a)
	aTop, _ := top.accounts.Find(p)
	aMid, _ := mid.accounts.Find(p)
	chk.Nil(aTop)
	chk.Nil(aMid)
}

func TestEnsureAccount_ScopesAreIndependent(t *testing.T) {
	chk := require.New(t)
	p1, p2 := &permits.Pool{}, &permits.Pool{}
	m := &ctxMeta{}

	a1 := m.ensureAccount(p1)
	a2 := m.ensureAccount(p2)
	chk.NotSame(a1, a2)
	chk.Same(a1, m.ensureAccount(p1))
	chk.Same(a2, m.ensureAccount(p2))
}

func TestEnsureAccount_SettledClaimantPanics(t *testing.T) {
	chk := require.New(t)
	m := &ctxMeta{}
	m.accounts.Close()
	chk.PanicsWithValue("streampool: ensureAccount on a settled admission",
		func() { m.ensureAccount(&permits.Pool{}) })
}

// TestBodyExitSealsAnchor pins the exit wiring: a body's releaseBodyContext
// runs the one anchor-sealing swap, so a meta held past its exit reads
// closed.
func TestBodyExitSealsAnchor(t *testing.T) {
	chk := require.New(t)
	ctx := context.Background()
	inScope(t, ctx, func(ctx context.Context) {
		wave := NewWave(ctx)

		var bodyMeta *ctxMeta
		launcher := NewTaskLauncher(func(bodyCtx context.Context) error {
			_, m := waveImplOf(wave).ctxMeta(bodyCtx)
			refMeta(m) // hold the meta past its exit for the probe below
			bodyMeta = m
			return nil
		})
		chk.NoError(launcher.In(wave).Start(ctx))
		chk.NoError(wave.Drain(ctx))

		found, closed := bodyMeta.accounts.Find(&permits.Pool{})
		chk.Nil(found)
		chk.True(closed, "body exit must seal the anchor")
		unrefMeta(bodyMeta)
	})
}

// TestNonBodyMetasBornSealed pins the born-sealed rule: every non-body mint
// (top-level dispatch, skim drive, per-item skim child, pin window, WithFlow
// call) starts with a closed anchor, so walks skip it and its release owes
// no settlement.
func TestNonBodyMetasBornSealed(t *testing.T) {
	chk := require.New(t)
	ctx := context.Background()
	p := &permits.Pool{}
	sealed := func(m *ctxMeta) bool {
		_, closed := m.accounts.Find(p)
		return closed
	}

	// Owned top-level mint (the ensureCtxMeta chokepoint), and the skim
	// drive meta derived over it.
	inScope(t, ctx, func(ctx context.Context) {
		wave := NewWave(ctx)
		tctx, topMeta, owned := waveImplOf(wave).topLevelCtxMeta(ctx, taskContext, func(contextType) {})
		chk.True(owned)
		chk.True(sealed(topMeta), "owned top-level mint")
		sctx, skimMeta, ownedSkim := waveImplOf(wave).skimCtxMeta(tctx)
		chk.True(ownedSkim)
		chk.True(sealed(skimMeta), "skim drive meta")
		releaseTopLevelContext(sctx)
		releaseTopLevelContext(tctx)
	})

	// Pin window.
	pctx := PinFlow(ctx)
	pm, ok := metaFromContext(pctx)
	chk.True(ok)
	chk.True(sealed(pm), "pin meta")
	chk.NoError(UnpinFlow(pctx))

	// Registering WithFlow call (an option forces the mint of its meta).
	tag := NewFlowTag()
	var scopeMetaSealed, scopeMetaFound bool
	chk.NoError(WithFlow(ctx, func(fctx context.Context) error {
		if m, ok := metaFromContext(fctx); ok {
			scopeMetaFound = true
			scopeMetaSealed = sealed(m)
		}
		return nil
	}, tag.Infuse()))
	chk.True(scopeMetaFound)
	chk.True(scopeMetaSealed, "WithFlow call meta")

	// Per-item skim handler child.
	var itemMetaSealed bool
	inScope(t, ctx, func(ctx context.Context) {
		wave2 := NewWave(ctx)
		skimmer := NewFnSkimmer(func(hctx context.Context, _ int, _ error) error {
			_, m := waveImplOf(wave2).ctxMeta(hctx)
			itemMetaSealed = sealed(m)
			return nil
		})
		launcher := NewTaskLauncher(func(bodyCtx context.Context) error {
			return skimmer.Submit(bodyCtx, 1)
		})
		chk.NoError(launcher.In(wave2).Start(ctx))
		chk.NoError(wave2.Drain(ctx))
	})
	chk.True(itemMetaSealed, "per-item skim child")
}

func TestEnsureAccount_ConcurrentSameMeta(t *testing.T) {
	chk := require.New(t)
	const callers = 4
	for range 100 {
		p := &permits.Pool{}
		m := &ctxMeta{}
		var wg sync.WaitGroup
		start := make(chan struct{})
		results := make([]*permits.Account, callers)
		for i := range callers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				results[i] = m.ensureAccount(p)
			}()
		}
		close(start)
		wg.Wait()
		for i := 1; i < callers; i++ {
			chk.Same(results[0], results[i])
		}
	}
}
