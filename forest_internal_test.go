// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"sync"
	"testing"

	"github.com/petenewcomb/streampool/internal/omnipool"
	"github.com/petenewcomb/streampool/internal/permits"
	"github.com/stretchr/testify/require"
)

// The walk tests build bare meta chains (the TestCurrentHeldPermit_Walk
// idiom) and assert forest structure while everything is live; nothing here
// recycles, so no settlement is required. The classify arm that skips a
// closed entry inside an open anchor needs a departure to fabricate (an
// account settled while its body still runs) and binds its test when the
// departure paths go live with the engine cut.

func TestEnsureAccount_SoloMetaIsRoot(t *testing.T) {
	chk := require.New(t)
	p := &permits.Pool{}
	m := &ctxMeta{}

	a := m.ensureAccount(p)
	chk.NotNil(a)
	chk.False(a.Closed())
	chk.Nil(a.Parent())

	got, anchorClosed := m.accounts.Find(p)
	chk.False(anchorClosed)
	chk.Same(a, got)

	// The second need finds the same account rather than installing another.
	chk.Same(a, m.ensureAccount(p))
}

func TestEnsureAccount_ChainInstallsTopDown(t *testing.T) {
	chk := require.New(t)
	p := &permits.Pool{}
	top := &ctxMeta{}
	mid := &ctxMeta{parent: top}
	leaf := &ctxMeta{parent: mid}

	a := leaf.ensureAccount(p)

	aTop, _ := top.accounts.Find(p)
	aMid, _ := mid.accounts.Find(p)
	chk.NotNil(aTop)
	chk.NotNil(aMid)
	chk.Nil(aTop.Parent(), "chain top is a forest root")
	chk.Same(aTop, aMid.Parent())
	chk.Same(aMid, a.Parent())
}

func TestEnsureAccount_AttachesAtOpenAncestor(t *testing.T) {
	chk := require.New(t)
	p := &permits.Pool{}
	top := &ctxMeta{}
	mid := &ctxMeta{parent: top}
	leaf := &ctxMeta{parent: mid}

	aTop := top.ensureAccount(p)
	a := leaf.ensureAccount(p)

	// The walk stopped at top's open account: mid filled in below it, and
	// top gained nothing new.
	aMid, _ := mid.accounts.Find(p)
	chk.Same(aTop, aMid.Parent())
	chk.Same(aMid, a.Parent())
	got, _ := top.accounts.Find(p)
	chk.Same(aTop, got)
}

func TestEnsureAccount_SkipsClosedAnchor(t *testing.T) {
	chk := require.New(t)
	p := &permits.Pool{}
	top := &ctxMeta{}
	mid := &ctxMeta{parent: top}
	leaf := &ctxMeta{parent: mid}

	// mid's body exited without ever opening: its anchor is closed and the
	// walk links leaf past it.
	chk.Nil(mid.accounts.Close())

	a := leaf.ensureAccount(p)
	aTop, _ := top.accounts.Find(p)
	chk.NotNil(aTop)
	chk.Same(aTop, a.Parent())

	got, anchorClosed := mid.accounts.Find(p)
	chk.Nil(got)
	chk.True(anchorClosed)
}

func TestEnsureAccount_PoolsAreIndependentForests(t *testing.T) {
	chk := require.New(t)
	p1, p2 := &permits.Pool{}, &permits.Pool{}
	top := &ctxMeta{}
	leaf := &ctxMeta{parent: top}

	a1 := leaf.ensureAccount(p1)
	a2 := leaf.ensureAccount(p2)
	chk.NotSame(a1, a2)

	t1, _ := top.accounts.Find(p1)
	t2, _ := top.accounts.Find(p2)
	chk.NotSame(t1, t2)
	chk.Same(t1, a1.Parent())
	chk.Same(t2, a2.Parent())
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
	wave := NewWave()

	var bodyMeta *ctxMeta
	launcher := NewTaskLauncher(func(bodyCtx context.Context) error {
		_, m := waveImplOf(wave).ctxMeta(bodyCtx)
		refMeta(m) // hold the meta past its exit for the probe below
		bodyMeta = m
		return nil
	})
	chk.NoError(launcher.In(wave).Start(ctx))
	chk.NoError(wave.CloseAndSkimAll(ctx))

	found, closed := bodyMeta.accounts.Find(&permits.Pool{})
	chk.Nil(found)
	chk.True(closed, "body exit must seal the anchor")
	unrefMeta(bodyMeta)
}

// TestNonBodyMetasBornSealed pins the born-sealed rule: every non-body mint
// (top-level dispatch, skim drive, per-item skim child, pin window, WithFlow
// scope) starts with a closed anchor, so walks skip it and its release owes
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
	wave := NewWave()
	tctx, topMeta, owned := waveImplOf(wave).topLevelCtxMeta(ctx, func(contextType) {})
	chk.True(owned)
	chk.True(sealed(topMeta), "owned top-level mint")
	sctx, skimMeta, ownedSkim := waveImplOf(wave).skimCtxMeta(tctx)
	chk.True(ownedSkim)
	chk.True(sealed(skimMeta), "skim drive meta")
	releaseTopLevelContext(sctx)
	releaseTopLevelContext(tctx)

	// Pin window.
	pctx := PinFlow(ctx)
	pm, ok := metaFromContext(pctx)
	chk.True(ok)
	chk.True(sealed(pm), "pin meta")
	chk.NoError(UnpinFlow(pctx))

	// Registering WithFlow scope (an option forces the scope meta mint).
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
	chk.True(scopeMetaSealed, "WithFlow scope meta")

	// Per-item skim handler child.
	var itemMetaSealed bool
	wave2 := NewWave()
	skimmer := NewFnSkimmer(func(hctx context.Context, _ int, _ error) error {
		_, m := waveImplOf(wave2).ctxMeta(hctx)
		itemMetaSealed = sealed(m)
		return nil
	})
	launcher := NewTaskLauncher(func(bodyCtx context.Context) error {
		return skimmer.Submit(bodyCtx, 1)
	})
	chk.NoError(launcher.In(wave2).Start(ctx))
	chk.NoError(wave2.CloseAndSkimAll(ctx))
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

func TestWaveIdleAccounts_ResolvesLiveWave(t *testing.T) {
	chk := require.New(t)
	p := &permits.Pool{}
	wv := wavePool.Get()
	m := &ctxMeta{wave: wv, waveRef: omnipool.NewWeakRef(wv)}

	at := m.waveIdleAccounts(p)
	chk.NotNil(at)
	found, closed := wv.idleAccounts.Find(p)
	chk.False(closed)
	chk.Same(at, found)
	// Resolution is find-or-create: a second hop of the same wave converges.
	chk.Same(at, m.waveIdleAccounts(p))

	wv.idleAccounts.Close()
	wavePool.Release(wv)
}

func TestWaveIdleAccounts_NoStampWithoutLiveWave(t *testing.T) {
	chk := require.New(t)
	p := &permits.Pool{}

	// A waveless meta (a bare chain hop) carries the zero capture.
	chk.Nil((&ctxMeta{}).waveIdleAccounts(p))

	// A capture of a finished incarnation fails its upgrade: the walk skips
	// rather than touching whatever lives in the recycled frame now.
	wv := wavePool.Get()
	ref := omnipool.NewWeakRef(wv)
	wavePool.Release(wv)
	m := &ctxMeta{waveRef: ref}
	chk.Nil(m.waveIdleAccounts(p))
}

// TestEnsureAccount_InstallsHomeWaveNode pins the install-side half of the
// stamp: materializing accounts for wave-bearing hops creates (once) the
// wave's per-pool discovery node, while waveless hops install stampless.
func TestEnsureAccount_InstallsHomeWaveNode(t *testing.T) {
	chk := require.New(t)
	p := &permits.Pool{}
	wv := wavePool.Get()
	top := &ctxMeta{}
	mid := &ctxMeta{parent: top, wave: wv, waveRef: omnipool.NewWeakRef(wv)}
	leaf := &ctxMeta{parent: mid, wave: wv, waveRef: omnipool.NewWeakRef(wv)}

	a := leaf.ensureAccount(p)
	chk.NotNil(a)

	at, closed := wv.idleAccounts.Find(p)
	chk.False(closed)
	chk.NotNil(at, "wave-bearing hops must anchor the discovery node")

	wv.idleAccounts.Close()
	wavePool.Release(wv)
}

// TestWaveDoneSweepSealsIdleAccounts pins the teardown wiring: the wave's
// Done hook runs the attachments sweep, so a node created mid-cycle is gone
// and the anchor reads closed once the wave drains.
func TestWaveDoneSweepSealsIdleAccounts(t *testing.T) {
	chk := require.New(t)
	ctx := context.Background()
	wave := NewWave()
	wv := waveImplOf(wave)
	p := &permits.Pool{}

	at, closed := wv.idleAccounts.Ensure(p)
	chk.False(closed)
	chk.NotNil(at)

	launcher := NewTaskLauncher(func(context.Context) error { return nil })
	chk.NoError(launcher.In(wave).Start(ctx))
	chk.NoError(wave.CloseAndSkimAll(ctx))

	_, closed = wv.idleAccounts.Find(p)
	chk.True(closed, "Done sweep must seal the idle-accounts anchor")
}

// TestEnsureAccount_ConcurrentConverges races sibling walks that share
// ancestors: every racer must end up under the same single account per
// (meta, pool), with edges agreeing on the winners.
func TestEnsureAccount_ConcurrentConverges(t *testing.T) {
	chk := require.New(t)
	const siblings = 8
	pools := [2]*permits.Pool{{}, {}}
	for range 100 {
		top := &ctxMeta{}
		mid := &ctxMeta{parent: top}
		leaves := make([]*ctxMeta, siblings)
		for i := range leaves {
			leaves[i] = &ctxMeta{parent: mid}
		}
		results := make([][2]*permits.Account, siblings)
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := range siblings {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				for k, p := range pools {
					results[i][k] = leaves[i].ensureAccount(p)
				}
			}()
		}
		close(start)
		wg.Wait()

		for k, p := range pools {
			aTop, _ := top.accounts.Find(p)
			aMid, _ := mid.accounts.Find(p)
			chk.NotNil(aTop)
			chk.NotNil(aMid)
			chk.Nil(aTop.Parent())
			chk.Same(aTop, aMid.Parent())
			for i := range siblings {
				a := results[i][k]
				chk.Same(aMid, a.Parent())
				got, _ := leaves[i].accounts.Find(p)
				chk.Same(a, got)
			}
		}
	}
}
