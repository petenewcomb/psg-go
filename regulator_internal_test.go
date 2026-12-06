// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/petenewcomb/streampool/internal/permits"
	"github.com/petenewcomb/streampool/internal/rdvq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func noopTask(context.Context) error { return nil }

func noopHandle(context.Context, int, error) error { return nil }

// buildTask is a helper that moves identity to its caller and forwards the
// caller's options.
func buildTask(opts ...Option) TaskLauncher {
	var buf [4]Option
	return NewTaskLauncher(noopTask, withCallerSkip(&buf, opts)...)
}

// buildTaskTwice is a helper over a helper: the moves add up.
func buildTaskTwice(opts ...Option) TaskLauncher {
	var buf [4]Option
	return buildTask(withCallerSkip(&buf, opts)...)
}

func TestRegulator_SiteIdentity(t *testing.T) {
	a := NewTaskLauncher(noopTask)
	b := NewTaskLauncher(noopTask)
	require.NotNil(t, a.reg)
	assert.NotSame(t, a.reg, b.reg, "two sites, two domains")

	inLoop := make([]*Regulator, 0, 3)
	for range 3 {
		inLoop = append(inLoop, NewTaskLauncher(noopTask).reg)
	}
	assert.Same(t, inLoop[0], inLoop[1], "one site, one domain")
	assert.Same(t, inLoop[1], inLoop[2])
	assert.NotSame(t, a.reg, inLoop[0])
}

func TestRegulator_WrappersResolveToTheUsersSite(t *testing.T) {
	regs := make([]*Regulator, 0, 12)
	for range 2 {
		regs = append(regs,
			NewLauncher[int](HandlerFunc[int](noopHandle)).reg,
			NewFnLauncher(noopHandle).reg,
			NewErrLauncher(func(context.Context, error) error { return nil }).reg,
			NewSkimmer[int](HandlerFunc[int](noopHandle)).reg,
			NewFnSkimmer(noopHandle).reg,
			NewErrSkimmer(func(context.Context, error) error { return nil }).reg,
		)
	}
	const kinds = 6
	seen := map[*Regulator]bool{}
	for i := range kinds {
		assert.Same(t, regs[i], regs[kinds+i], "constructor %d: same site on each pass", i)
		assert.False(t, seen[regs[i]], "constructor %d: a site of its own", i)
		seen[regs[i]] = true
	}
}

func TestRegulator_FunnelsAndResequencers(t *testing.T) {
	inPool(t, context.Background(), func(ctx context.Context) {
		wave := NewWave(ctx)
		regs := make([]*Regulator, 0, 12)
		for range 2 {
			regs = append(regs,
				NewFnFunnel(wave, func() Accumulator[int] { return nil }).reg,
				NewErrFunnel(wave, func(context.Context, error) (time.Time, error) { return time.Time{}, nil }, nil).reg,
				NewResequencer[int](wave, 0, HandlerFunc[int](noopHandle)).funnel.reg,
				NewFnResequencer(wave, 0, noopHandle).funnel.reg,
				NewRangeResequencer[int](wave, 0, HandlerFunc[int](noopHandle)).funnel.reg,
				NewFnRangeResequencer(wave, 0, noopHandle).funnel.reg,
			)
		}
		const kinds = 6
		seen := map[*Regulator]bool{}
		for i := range kinds {
			assert.Same(t, regs[i], regs[kinds+i], "constructor %d: same site on each pass", i)
			assert.False(t, seen[regs[i]], "constructor %d: a site of its own", i)
			seen[regs[i]] = true
		}
	})
}

func TestRegulator_Helpers(t *testing.T) {
	a := buildTask()
	b := buildTask()
	assert.NotSame(t, a.reg, b.reg, "a helper moves identity to each of its callers")
	twice := make([]*Regulator, 0, 2)
	for range 2 {
		twice = append(twice, buildTaskTwice().reg)
	}
	assert.Same(t, twice[0], twice[1], "nested helpers resolve to the outer caller's site")
	assert.NotSame(t, twice[0], a.reg)
	assert.NotSame(t, twice[0], buildTaskTwice().reg)
}

func TestRegulator_RegulatedBy(t *testing.T) {
	r1, r2 := NewRegulator(), NewRegulator()
	assert.Same(t, r1, NewTaskLauncher(noopTask, RegulatedBy(r1)).reg)
	assert.Same(t, r2, NewTaskLauncher(noopTask, RegulatedBy(r1), RegulatedBy(r2)).reg, "the last wins")
	assert.Same(t, r1, buildTask(RegulatedBy(r1)).reg, "a helper forwards it")
	assert.Panics(t, func() { RegulatedBy(nil) })
	assert.Panics(t, func() { RegulatedAtCaller(-1) })
}

func TestRegulator_PartitionKeepsTheDomain(t *testing.T) {
	inPool(t, context.Background(), func(ctx context.Context) {
		f := NewFnFunnel(NewWave(ctx), func() Accumulator[int] { return nil })
		p := f.Partition()
		assert.Same(t, f.reg, p.reg)
		assert.NotEqual(t, f.id, p.id, "a partition has its own instances")
	})
}

func TestRegulator_ConstructionAllocs(t *testing.T) {
	r := NewRegulator()
	site := func() { _ = NewTaskLauncher(noopTask) }
	named := func() { _ = NewTaskLauncher(noopTask, RegulatedBy(r)) }
	helper := func() { _ = buildTask() }
	site()
	helper()
	base := testing.AllocsPerRun(200, named)
	assert.InDelta(t, base, testing.AllocsPerRun(200, site), 0, "the site capture allocates nothing")
	assert.InDelta(t, base, testing.AllocsPerRun(200, helper), 0, "nor does a helper's move")
}

// fakeGrounding is a grounding whose saturation the test sets.
type fakeGrounding struct {
	sat     atomic.Bool
	waiters rdvq.Waiters[permits.Wake]
}

func (g *fakeGrounding) Saturated() bool                                { return g.sat.Load() }
func (g *fakeGrounding) SaturationWaiters() *rdvq.Waiters[permits.Wake] { return &g.waiters }

func TestRegulator_GroundingSet(t *testing.T) {
	r := NewRegulator()
	a, b := &fakeGrounding{}, &fakeGrounding{}
	a.sat.Store(true)
	b.sat.Store(true)
	assert.Nil(t, r.saturatedMember(nil, false), "an empty domain holds nothing")
	r.learn(a)
	r.learn(a)
	r.learn(b)
	require.Len(t, *r.set.Load(), 2, "a member joins once")
	assert.Same(t, a, r.saturatedMember(nil, false))

	a.sat.Store(false)
	assert.Same(t, b, r.saturatedMember(nil, false), "an unsaturated member holds nothing")
	b.sat.Store(false)
	assert.Nil(t, r.saturatedMember(nil, false))
	assert.Nil(t, r.set.Load(), "unsaturated members leave the set")

	var nilReg *Regulator
	nilReg.learn(a)
	assert.Nil(t, nilReg.saturatedMember(nil, false), "no domain learns nothing")
}

// TestRegulator_BodyParkTeachesItsDomain: a body that parks submitting into
// a busy limiter teaches its own op's domain the child op's Regulator, whose
// unstarted ops hold the backlog.
func TestRegulator_BodyParkTeachesItsDomain(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	inPool(t, ctx, func(ctx context.Context) {
		wave := NewWave(ctx)
		l := NewSemaphore(1)
		parentReg, childReg := NewRegulator(), NewRegulator()
		release := make(chan struct{})
		child := NewTaskLauncher(func(context.Context) error {
			<-release
			return nil
		}, RegulatedBy(childReg)).WithLimits(l)
		learned := make(chan bool, 1)
		parent := NewTaskLauncher(func(ctx context.Context) error {
			for range 3 {
				if err := child.Start(ctx); err != nil {
					return err
				}
			}
			learned <- parentReg.has(childReg)
			return nil
		}, RegulatedBy(parentReg))
		require.NoError(t, parent.In(wave).Start(ctx))
		go func() {
			time.Sleep(100 * time.Millisecond)
			close(release)
		}()
		require.NoError(t, wave.Drain(ctx))
		assert.True(t, <-learned, "the parent parked submitting to child and learned child's domain")
		assert.Zero(t, childReg.unstarted.Load(), "every child started")
		assert.Nil(t, parentReg.saturatedMember(nil, false), "child's backlog drained: it leaves the set")
	})
}
