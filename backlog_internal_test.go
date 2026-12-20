// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/petenewcomb/streampool/internal/gomaxprocs"
	"github.com/petenewcomb/streampool/internal/permits"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// turnTaker is a waiting party that records when it is given the turn.
type turnTaker struct{ turns int }

func (p *turnTaker) Receive(permits.Wake) { p.turns++ }

// TestBacklog_TurnPassesInOrder: each clearing gives the turn to the party
// that waited longest, one turn at a time; an arrival passes meanwhile.
func TestBacklog_TurnPassesInOrder(t *testing.T) {
	b := &backlog{}
	b.init(nil)
	assert.False(t, b.saturated())
	b.enter()
	b.enter()
	var first, second turnTaker
	for _, p := range []*turnTaker{&first, &second} {
		_, standing := b.waiters.Listen(b.saturated, p)
		require.True(t, standing)
	}
	b.leave()
	assert.Equal(t, []int{1, 0}, []int{first.turns, second.turns})
	assert.True(t, b.busy(), "the first waiter has the turn")
	assert.False(t, b.saturated(), "an arrival passes while it wakes up")
	b.leave()
	assert.Equal(t, 0, second.turns, "one turn at a time")
	b.endTurn()
	assert.Equal(t, 1, second.turns)
	b.endTurn()
	assert.False(t, b.busy(), "nobody waits")
}

// TestBacklog_TurnWaitsForSaturationToClear: a turn that ends while the
// backlog is saturated again is not given on until it clears.
func TestBacklog_TurnWaitsForSaturationToClear(t *testing.T) {
	b := &backlog{}
	b.init(nil)
	b.enter()
	b.enter()
	var first, second turnTaker
	for _, p := range []*turnTaker{&first, &second} {
		_, standing := b.waiters.Listen(b.saturated, p)
		require.True(t, standing)
	}
	b.leave()
	b.enter() // the first waiter's unit
	b.endTurn()
	assert.Zero(t, second.turns)
	b.leave()
	assert.Equal(t, 1, second.turns)
	b.endTurn()
}

// TestBacklog_NoTurnIsLost: parties that wait, give up and pass at once all
// finish, and the backlog ends open.
func TestBacklog_NoTurnIsLost(t *testing.T) {
	b := &backlog{}
	b.init(nil)
	var wg sync.WaitGroup
	var passed atomic.Int64
	const parties, rounds = 16, 2000
	for i := range parties {
		wg.Go(func() {
			for r := range rounds {
				giveUp := (i+r)%3 == 0
				for b.saturated() {
					_, turn := b.waiters.WaitFunc(b.saturated, func(ch <-chan permits.Wake) (permits.Wake, bool) {
						if !giveUp {
							return <-ch, true
						}
						select {
						case n := <-ch:
							return n, true
						default:
							return permits.Wake{}, false
						}
					})
					if turn {
						b.enter()
						b.endTurn()
						b.leave()
						break
					}
				}
				b.enter()
				b.leave()
				passed.Add(1)
			}
		})
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(60 * time.Second):
		t.Fatalf("a party waits for a lost turn: %d of %d passes, count=%d turn=%v empty=%v",
			passed.Load(), parties*rounds, b.count.Load(), b.turn.Load(), b.waiters.Empty())
	}
	assert.False(t, b.busy())
	assert.Zero(t, b.count.Load())
}

// TestBacklog_TurnChainLetsARunnableGoroutineRun: with one processor, a
// goroutine that becomes runnable while the turn passes from waiter to
// waiter gets the processor within a few turns.
func TestBacklog_TurnChainLetsARunnableGoroutineRun(t *testing.T) {
	before := runtime.GOMAXPROCS(1)
	gomaxprocs.Refresh()
	t.Cleanup(func() {
		runtime.GOMAXPROCS(before)
		gomaxprocs.Refresh()
	})
	b := &backlog{}
	b.init(nil)
	b.enter()
	b.enter() // saturated: the parties wait

	// The bystander runs once for each tick. sinceItRan counts the turns
	// taken since it last ran.
	tick := make(chan struct{}, 1)
	var sinceItRan, worst atomic.Int64
	bystander := make(chan struct{})
	go func() {
		defer close(bystander)
		for range tick {
			sinceItRan.Store(0)
		}
	}()

	const parties = 1000
	var registered, turns atomic.Int64
	var wg sync.WaitGroup
	for range parties {
		wg.Go(func() {
			_, turn := b.waiters.WaitFunc(
				func() bool { registered.Add(1); return b.saturated() },
				func(ch <-chan permits.Wake) (permits.Wake, bool) { return <-ch, true },
			)
			if !turn {
				return
			}
			turns.Add(1)
			if n := sinceItRan.Add(1); n > worst.Load() {
				worst.Store(n)
			}
			select {
			case tick <- struct{}{}:
			default:
			}
			b.endTurn()
		})
	}
	require.Eventually(t, func() bool { return registered.Load() >= parties }, 10*time.Second, time.Millisecond)
	b.leave() // unsaturated: the party that waited longest gets the turn
	wg.Wait()
	close(tick)
	<-bystander
	b.leave()
	assert.Equal(t, int64(parties), turns.Load(), "each party got the turn")
	assert.LessOrEqual(t, worst.Load(), int64(4), "turns taken while the bystander was runnable")
}
