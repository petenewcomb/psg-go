// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"testing"
	"time"

	"github.com/petenewcomb/streampool/internal/permits"
	"github.com/petenewcomb/streampool/internal/rdvq"
	"github.com/stretchr/testify/require"
)

// Bodies parked at an unsaturated skim backlog hold back top-level submits. When
// the last one leaves without the turn, the longest waiter must be woken, and its
// endTurn must wake the next.
func TestBacklog_TopLevelSubmitsWokenInTurn(t *testing.T) {
	require.NoError(t, WithPool(t.Context(), func(ctx context.Context) error {
		top, _ := metaFromContext(ctx)
		b := &top.wave.scope.unskimmed
		require.False(t, b.holdsIntake())
		b.park()
		require.True(t, b.holdsIntake())

		const waiters = 3
		ready, turns := make(chan struct{}), make(chan bool)
		for range waiters {
			go func() {
				_, turn := b.WaitFunc(b.shouldWait, func(ch <-chan permits.Wake) (permits.Wake, bool) {
					ready <- struct{}{}
					select {
					case w := <-ch:
						return w, true
					case <-time.After(5 * time.Second):
						return permits.Wake{}, false
					}
				})
				if turn {
					b.endTurn()
				}
				turns <- turn
			}()
			<-ready
		}
		b.unpark(false)
		woken := 0
		for range waiters {
			if <-turns {
				woken++
			}
		}
		require.Equal(t, waiters, woken)
		return nil
	}))
}

// A top-level submit that has waited longest does not get the turn while a body
// waits, and gets it when none does.
func TestBacklog_BodiesBeforeTopLevelSubmits(t *testing.T) {
	var b backlog
	b.init(nil)
	b.enter()
	b.enter()
	order := make(chan string, 3)
	ready := make(chan struct{})
	wait := func(name string, list *rdvq.Waiters[permits.Wake], confirm func() bool, done func(turn bool)) {
		go func() {
			_, turn := list.WaitFunc(confirm, func(ch <-chan permits.Wake) (permits.Wake, bool) {
				ready <- struct{}{}
				select {
				case w := <-ch:
					return w, true
				case <-time.After(5 * time.Second):
					return permits.Wake{}, false
				}
			})
			if !turn {
				name += " timed out"
			}
			order <- name
			done(turn)
			if turn {
				b.endTurn()
			}
		}()
		<-ready
	}
	wait("top", &b.intake, b.holdsIntake, func(bool) {})
	for _, name := range []string{"body 1", "body 2"} {
		b.park()
		wait(name, &b.bodies, b.saturated, b.unpark)
	}
	b.leave()
	require.Equal(t, "body 1", <-order)
	require.Equal(t, "body 2", <-order)
	require.Equal(t, "top", <-order)
	b.leave()
}
