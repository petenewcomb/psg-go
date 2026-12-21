// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package trace

import (
	"fmt"
	"sync/atomic"

	"github.com/petenewcomb/streampool/internal/omnipool"
)

// ID identifies a traced object — a work item, a flow — so that its log lines
// can be correlated across goroutines. IDs are drawn only while tracing is on;
// 0 means none was drawn. An ID is unique but carries no order: it is a
// sequence number within one of many sequences.
//
// Each sequence is held by a pooled counter object, so drawing an ID writes
// only memory the drawing goroutine owns at that moment; the pool keeps a
// counter per processor in practice. A global counter numbers the sequences,
// and is written only when the pool makes a new counter object: about once per
// processor, and again after garbage collection empties the pool.
type ID uint64

// idCountBits is the width of an ID's count within its sequence; the remaining
// high bits number the sequence. A sequence that runs out starts a new one.
const idCountBits = 32

// idSequences numbers the sequences; 0 is never used, so no ID is 0.
var idSequences atomic.Uint64

var idPool = omnipool.For[idSequence]()

// idSequence is one sequence's state, owned by whoever holds it.
type idSequence struct {
	number uint64
	count  uint64
}

// Init implements [omnipool.Initer]: a new counter object starts a new sequence.
func (s *idSequence) Init() { s.number = idSequences.Add(1) }

// Reset implements [omnipool.Resetter]: a returned counter keeps its sequence.
func (s *idSequence) Reset() {}

// NewID draws an ID from this processor's sequence.
func NewID() ID {
	s := idPool.Get()
	if s.count == 1<<idCountBits-1 {
		s.Init()
		s.count = 0
	}
	s.count++
	id := ID(s.number<<idCountBits | s.count)
	idPool.Release(s)
	return id
}

// String prints an ID as sequence.count.
func (id ID) String() string {
	return fmt.Sprintf("%d.%d", uint64(id)>>idCountBits, uint64(id)&(1<<idCountBits-1))
}
