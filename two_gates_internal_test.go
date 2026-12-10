// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestRegulator_TurnPassesAnotherMembersTurn: a party that has the turn at one
// member stops at another only if that one is saturated, and so does an
// arrival. If another party's turn stopped them, the parties of two members
// would hand their turns round and none would pass.
func TestRegulator_TurnPassesAnotherMembersTurn(t *testing.T) {
	r := NewRegulator()
	a, b := newFakeGrounding(), newFakeGrounding()
	r.learn(a)
	r.learn(b)
	a.open()
	b.open()
	a.b.turn.Store(true)
	b.b.turn.Store(true)
	assert.Nil(t, r.closedMember(nil, false, nil), "an arrival passes both")
	assert.Nil(t, r.closedMember(nil, false, &a.b), "a's turn passes b")
	assert.Nil(t, r.closedMember(nil, false, &b.b), "b's turn passes a")
	assert.True(t, r.has(a) && r.has(b), "members with a turn out stay")
	b.b.count.Store(2)
	assert.Same(t, b, r.closedMember(nil, false, &a.b), "a saturated member still stops it")
}
