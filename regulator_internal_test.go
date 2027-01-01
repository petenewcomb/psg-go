// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func noopTask(context.Context) error { return nil }

func noopHandle(context.Context, int, error) error { return nil }

func noopAt[P any](context.Context, P, int, error) error { return nil }

// buildTask is a helper that moves identity to its caller and forwards the
// caller's options.
func buildTask(opts ...RegulationOption) TaskLauncher {
	var buf [4]RegulationOption
	return NewTaskLauncher(noopTask, append(append(buf[:0], opts...), RegulatedAtCaller(1))...)
}

// buildTaskTwice is a helper over a helper: the moves add up.
func buildTaskTwice(opts ...RegulationOption) TaskLauncher {
	var buf [4]RegulationOption
	return buildTask(append(append(buf[:0], opts...), RegulatedAtCaller(1))...)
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
	inScope(t, context.Background(), func(ctx context.Context) {
		wave := NewWave(ctx)
		regs := make([]*Regulator, 0, 12)
		for range 2 {
			regs = append(regs,
				NewMultiFunnel(NewAccumulatorFactory(func() Accumulator[int] { return nil })).In(wave).reg,
				NewFunnel(NewAccumulatorFactory(func() Accumulator[int] { return nil })).reg,
				NewResequencer[int](0, ResequencerHandlerFunc[int](noopAt[Position])).In(wave).funnel.reg,
				NewFnResequencer(0, noopAt[Position]).In(wave).funnel.reg,
				NewRangeResequencer[int](0, RangeResequencerHandlerFunc[int](noopAt[Range])).In(wave).funnel.reg,
				NewFnRangeResequencer(0, noopAt[Range]).In(wave).funnel.reg,
			)
		}
		const kinds = 6
		seen := map[*Regulator]bool{}
		for i := range kinds {
			assert.NotZero(t, regs[i].PC())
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
	inScope(t, context.Background(), func(ctx context.Context) {
		f := NewMultiFunnel(NewAccumulatorFactory(func() Accumulator[int] { return nil })).In(NewWave(ctx))
		p := f.Partition()
		assert.Same(t, f.reg, p.reg)
		assert.NotEqual(t, f.queue, p.queue, "a partition has its own instances")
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

// newFakeGrounding returns a saturated backlog that no unit waits at, for a
// test that clears it (unsaturate).
func newFakeGrounding() *backlog {
	b := &backlog{}
	b.init(nil)
	b.count.Store(2)
	return b
}

// unsaturate clears b's saturation, as units leaving the bottleneck do.
func unsaturate(b *backlog) {
	b.count.Store(0)
	b.open()
}

// members returns r's grounding set.
func (r *Regulator) members() (members []*backlog) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.walk(func(b *backlog) bool {
		members = append(members, b)
		return false
	})
	return members
}

// has reports whether b is in r's grounding set.
func (r *Regulator) has(b *backlog) bool { return slices.Contains(r.members(), b) }

// TestRegulator_LearnAllocs: members that leave the set and join again, as they do for
// each item near the saturation point, allocate nothing, whatever the set's size.
func TestRegulator_LearnAllocs(t *testing.T) {
	if raceEnabledInternal {
		t.Skip("sync.Pool drops objects at random under -race")
	}
	for _, size := range []int{1, 2, 12} {
		r, rs := NewRegulator(), newTestWaveImpl().scope
		members := []*backlog{&rs.unskimmed}
		for len(members) < size {
			members = append(members, newFakeGrounding())
		}
		cycle := func() {
			for _, b := range members {
				b.count.Store(2)
				r.learn(b)
			}
			for _, b := range members {
				if r.closedMember(rs, false, nil) == nil {
					t.Fatal("the members do not hold a submit")
				}
				b.count.Store(0)
			}
			if r.closedMember(rs, false, nil) != nil || !r.groundings.Empty() {
				t.Fatal("the members did not leave")
			}
		}
		assert.Zero(t, testing.AllocsPerRun(100, cycle), "%d members", size)
	}
}

// TestRegulator_MembersLeaveFromAnyPlace: the members that stay are the ones that are
// busy, wherever the others were.
func TestRegulator_MembersLeaveFromAnyPlace(t *testing.T) {
	for leaving := range 1 << 4 {
		r := NewRegulator()
		var stay []*backlog
		for i := range 4 {
			b := newFakeGrounding()
			r.learn(b)
			r.learn(b) // a member joins once
			if leaving&(1<<i) != 0 {
				b.count.Store(0)
			} else {
				stay = append(stay, b)
			}
		}
		require.Len(t, r.members(), 4)
		r.prune()
		assert.ElementsMatch(t, stay, r.members(), "leaving %04b", leaving)
	}
}

// TestRegulator_HoldsItsScopeMembers: a scope is not recycled while its skim
// backlog is a member.
func TestRegulator_HoldsItsScopeMembers(t *testing.T) {
	r, other := NewRegulator(), newFakeGrounding()
	rs := runScopePool.Get()
	rs.ctx = context.Background() // Reset clears it
	rs.unskimmed.count.Store(2)
	r.learn(other)
	r.learn(&rs.unskimmed)
	runScopePool.Release(rs)
	assert.NotNil(t, rs.ctx, "recycled while a member")
	rs.unskimmed.count.Store(0)
	r.prune()
	assert.Nil(t, rs.ctx, "still held after it left")
	assert.Equal(t, []*backlog{other}, r.members())
}

// TestRegulator_ReadNoticesAReusedNode: a node leaves the set while a submit reads
// it, and joins another Regulator's set, in front of a member there. The submit must
// not go on to that member.
func TestRegulator_ReadNoticesAReusedNode(t *testing.T) {
	reused := false
	for range 100 { // the pool may hand out another node
		r, other := NewRegulator(), NewRegulator()
		mine, foreign := newFakeGrounding(), newFakeGrounding()
		r.learn(mine)
		other.learn(foreign)
		node, moved := r.groundings.Front(), false
		got := r.find(func(b *backlog) bool {
			if !moved { // the read stands on the node
				moved = true
				mine.count.Store(0)
				r.prune()
				other.learn(newFakeGrounding())
				reused = reused || other.groundings.Front() == node
			}
			return b == foreign
		})
		require.Nil(t, got, "the answer is another Regulator's member")
	}
	if !raceEnabledInternal {
		assert.True(t, reused, "no node was reused: the test shows nothing")
	}
}

// TestRegulator_ReadsStayInTheirSet: submits of many domains read while members come
// and go and the domains exchange nodes. No read may answer with a member that its own
// domain never learned. Each read yields on every node, so that nodes move meanwhile.
func TestRegulator_ReadsStayInTheirSet(t *testing.T) {
	const domains, bottlenecks = 4, 3
	var (
		r     [domains]*Regulator
		own   [domains][bottlenecks]*backlog
		stop  atomic.Bool
		reads atomic.Int64
		wg    sync.WaitGroup
	)
	for d := range r {
		r[d] = NewRegulator()
		for i := range own[d] {
			own[d][i] = newFakeGrounding()
		}
	}
	for d := range r {
		wg.Add(2)
		go func() { // the bottlenecks fill and clear
			defer wg.Done()
			for i := 0; !stop.Load(); i++ {
				b := own[d][i%bottlenecks]
				b.count.Store(2)
				r[d].learn(b)
				own[d][(i+1)%bottlenecks].count.Store(0)
				r[d].prune()
				runtime.Gosched()
			}
		}()
		go func() {
			defer wg.Done()
			for !stop.Load() {
				reads.Add(1)
				if r[d].find(func(b *backlog) bool {
					runtime.Gosched()
					return !slices.Contains(own[d][:], b)
				}) != nil {
					t.Errorf("a read in domain %d answered with a member of another domain", d)
					return
				}
			}
		}()
	}
	time.Sleep(200 * time.Millisecond)
	stop.Store(true)
	wg.Wait()
	t.Logf("%d reads, %d removals in domain 0", reads.Load(), r[0].removals.Load())
}

func TestRegulator_GroundingSet(t *testing.T) {
	r := NewRegulator()
	a, b := newFakeGrounding(), newFakeGrounding()
	assert.Nil(t, r.closedMember(nil, false, nil), "an empty domain holds nothing")
	r.learn(a)
	r.learn(a)
	r.learn(b)
	require.Len(t, r.members(), 2, "a member joins once")
	first := r.closedMember(nil, false, nil)
	require.Contains(t, []*backlog{a, b}, first)

	unsaturate(a)
	assert.Same(t, b, r.closedMember(nil, false, nil), "an unsaturated member holds nothing")
	unsaturate(b)
	assert.Nil(t, r.closedMember(nil, false, nil))
	assert.Empty(t, r.members(), "unsaturated members leave the set")

	var nilReg *Regulator
	nilReg.learn(a)
	assert.Nil(t, nilReg.closedMember(nil, false, nil), "no domain learns nothing")
}

// TestRegulator_BodyParkTeachesItsDomain: a body that parks submitting into
// a busy limiter teaches its own op's domain the child op's Regulator, whose
// count holds the backlog.
func TestRegulator_BodyParkTeachesItsDomain(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	inScope(t, ctx, func(ctx context.Context) {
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
			learned <- parentReg.has(&childReg.permitWaiting)
			return nil
		}, RegulatedBy(parentReg))
		require.NoError(t, parent.In(wave).Start(ctx))
		go func() {
			time.Sleep(100 * time.Millisecond)
			close(release)
		}()
		require.NoError(t, wave.Drain(ctx))
		assert.True(t, <-learned, "the parent parked submitting to child and learned child's domain")
		assert.Zero(t, childReg.permitWaiting.count.Load(), "no child waits")
		assert.Nil(t, parentReg.closedMember(nil, false, nil), "child's backlog drained: it leaves the set")
	})
}
