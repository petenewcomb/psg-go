// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

// Package shard spreads updates of one value across several copies, each
// behind its own lock, so that goroutines on different processors rarely
// meet. A caller acquires a shard chosen at random, updates its copy, and
// releases it; a reader visits every shard in turn and combines the copies.
//
// The benchmark harness records with it. It is deliberately independent of
// streampool's own machinery, so that what measures the frameworks is the
// same for each of them and does not move when streampool changes.
//
// Nothing on the acquiring path writes memory that other shards' users
// write: the shard is picked with the runtime's per-thread generator (no
// shared counter), and each shard sits on cache lines of its own. Every
// acquisition counts itself, and one that found its shard's lock held also
// counts a contention, so the caller can report how often its own updates
// waited for each other.
package shard

import (
	"math/rand/v2"
	"sync"

	"golang.org/x/sys/cpu"
)

// Set is a fixed set of shards, each holding a copy of T. The zero value is
// not usable; construct one with [New].
type Set[T any] struct {
	shards []shard[T]
}

type shard[T any] struct {
	_         cpu.CacheLinePad
	mu        sync.Mutex
	acquired  uint64 // guarded by mu
	contended uint64 // guarded by mu
	value     T
	_         cpu.CacheLinePad
}

// New returns a Set of n shards (at least 1), each copy the zero T. A
// caller that needs the copies prepared visits them with [Set.Shard] before
// sharing the Set.
func New[T any](n int) *Set[T] {
	return &Set[T]{shards: make([]shard[T], max(n, 1))}
}

// Held is an acquired shard. Its copy is the holder's until [Held.Release].
type Held[T any] struct {
	s *shard[T]
}

// Acquire locks a shard chosen at random and returns it.
func (s *Set[T]) Acquire() Held[T] {
	sh := &s.shards[rand.N(len(s.shards))] //nolint:gosec // G404: a shard choice, not a secret
	if !sh.mu.TryLock() {
		sh.mu.Lock()
		sh.contended++
	}
	sh.acquired++
	return Held[T]{s: sh}
}

// Value is the held shard's copy.
func (h Held[T]) Value() *T { return &h.s.value }

// Release unlocks the held shard.
func (h Held[T]) Release() { h.s.mu.Unlock() }

// Len is the number of shards.
func (s *Set[T]) Len() int { return len(s.shards) }

// Shard locks shard i and returns it, for a reader or an initializer that
// visits every shard.
func (s *Set[T]) Shard(i int) Held[T] {
	sh := &s.shards[i]
	sh.mu.Lock()
	return Held[T]{s: sh}
}

// Counts sums, across the shards, the acquisitions and the acquisitions
// that found their shard's lock held.
func (s *Set[T]) Counts() (acquired, contended uint64) {
	for i := range s.shards {
		sh := &s.shards[i]
		sh.mu.Lock()
		acquired += sh.acquired
		contended += sh.contended
		sh.mu.Unlock()
	}
	return acquired, contended
}
