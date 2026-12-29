// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"testing"
	"time"

	"github.com/petenewcomb/streampool/internal/permits"
	"github.com/stretchr/testify/require"
)

// A top-level submit waits at an unsaturated backlog while a body is parked
// there; a body's submit does not. When the body leaves without the turn,
// nothing else looks for a waiter, so its unpark must wake the submit.
func TestBacklog_ParkedBodyHoldsTopLevelSubmits(t *testing.T) {
	r := NewRegulator()
	b := &NewRegulator().permitWaiting
	r.learn(b)
	b.park()
	require.Same(t, b, r.closed(nil, false, true, nil), "a top-level submit waits")
	require.Nil(t, r.closed(nil, false, false, nil), "a body passes")
	require.Same(t, b, r.closed(nil, false, true, nil), "the look of a body does not unlearn the member")

	waiting, woken := make(chan struct{}), make(chan bool, 1)
	go func() {
		_, turn := b.WaitFunc(b.shouldWait, func(ch <-chan permits.Wake) (permits.Wake, bool) {
			close(waiting)
			select {
			case w := <-ch:
				return w, true
			case <-time.After(10 * time.Second):
				return permits.Wake{}, false
			}
		})
		woken <- turn
	}()
	<-waiting
	b.unpark(false)
	require.True(t, <-woken, "the submit is woken when the body leaves")
	b.endTurn()
	require.Nil(t, r.closed(nil, false, true, nil), "nothing is parked")
}
