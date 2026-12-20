// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import "github.com/petenewcomb/streampool/internal/permits"

// binding pairs a permit Pool with an op's optional per-value weigher (nil ⟹ plain,
// weight 1).
type binding[T any] struct {
	pool  *permits.Pool
	weigh func(T) int
}

// bindings is the set of limiters an op acquires from, kept in CANONICAL GLOBAL
// ACQUISITION ORDER — ascending pool rank — so a joint acquirer blocked at one
// limiter holds only limiters ordered before it: every wait-for edge points up
// the order and no cycle can close (weighted-acquisition.md §"Multi-limiter: the
// FIFO under joint admission"). nil ⟹ unlimited. Every op stores one per gated
// body kind and binds through it; every dispatch acquires all members jointly, in
// order.
type bindings[T any] []binding[T]

// add returns b with (pool, weigh) inserted in canonical order. It COPIES rather
// than mutates, so the ops' builder methods keep their copy-with-modification
// semantics (a derived op must not disturb its parent's set). Panics if pool is
// already bound — binding the same limiter twice to one op is a user error, not a
// silent no-op.
func (b bindings[T]) add(pool *permits.Pool, weigh func(T) int) bindings[T] {
	rank := pool.Rank()
	out := make(bindings[T], 0, len(b)+1)
	inserted := false
	for _, x := range b {
		switch xr := x.pool.Rank(); {
		case xr == rank:
			panic("streampool: the same limiter is bound more than once to an op")
		case !inserted && xr > rank:
			out = append(out, binding[T]{pool: pool, weigh: weigh})
			inserted = true
		}
		out = append(out, x)
	}
	if !inserted {
		out = append(out, binding[T]{pool: pool, weigh: weigh})
	}
	return out
}

// addLimiters binds each plain limiter at weight 1. The zero (unlimited) Limiter
// gates nothing and is skipped.
func (b bindings[T]) addLimiters(ls ...Limiter) bindings[T] {
	for _, l := range ls {
		if l.pool != nil {
			b = b.add(l.pool, nil)
		}
	}
	return b
}

// addWeightLimiters binds each weighted limiter with its weigher.
func (b bindings[T]) addWeightLimiters(wls ...WeightLimiter[T]) bindings[T] {
	for _, wl := range wls {
		b = b.add(wl.limiter.weightedPool(), wl.weigh)
	}
	return b
}

// addLimiterSet binds every member of a canonicalized [LimiterSet] at weight 1.
func (b bindings[T]) addLimiterSet(s LimiterSet) bindings[T] {
	for _, pool := range s.pools {
		b = b.add(pool, nil)
	}
	return b
}

// addWeightLimiterSet binds every member of a canonicalized [WeightLimiterSet].
func (b bindings[T]) addWeightLimiterSet(s WeightLimiterSet[T]) bindings[T] {
	for _, x := range s.bindings {
		b = b.add(x.pool, x.weigh)
	}
	return b
}

// hold builds the joint hold one dispatch of value acquires: one pooled
// heldPermit per binding, in canonical order — the lowest-rank binding is the
// head handle and the higher-rank ones follow it, acquired jointly in that order
// at the gate. Each is stamped with its Pool and the weight the gate reserves (the
// weigher applied to value, else 1). nil for an unlimited op. The account anchor
// (h.meta) is stamped once the body context is borrowed.
func (b bindings[T]) hold(value T) *heldPermit {
	if len(b) == 0 {
		return nil
	}
	head := b[0].hold(value)
	last := head
	for _, x := range b[1:] {
		last.next = x.hold(value)
		last = last.next
	}
	return head
}

func (b binding[T]) hold(value T) *heldPermit {
	h := heldPermitPool.Get()
	h.pool = b.pool
	h.weight = 1
	if b.weigh != nil {
		h.weight = b.weigh(value)
	}
	return h
}

// insertPool is bindings.add for the weigher-free (plain) case, over a bare pool slice.
func insertPool(pools []*permits.Pool, pool *permits.Pool) []*permits.Pool {
	rank := pool.Rank()
	out := make([]*permits.Pool, 0, len(pools)+1)
	inserted := false
	for _, p := range pools {
		switch pr := p.Rank(); {
		case pr == rank:
			panic("streampool: the same limiter appears more than once in a set")
		case !inserted && pr > rank:
			out = append(out, pool)
			inserted = true
		}
		out = append(out, p)
	}
	if !inserted {
		out = append(out, pool)
	}
	return out
}

// LimiterSet is a reusable, canonicalized bundle of plain [Limiter]s — built once (sorted
// into canonical acquisition order, duplicate-scanned, frozen) and bound to many ops of
// EVERY value type via [Launcher.WithLimiterSet]. Each dispatch acquires a weight-1 permit
// from every member.
//
// The zero-value (unlimited) Limiter is dropped on construction (it gates nothing).
type LimiterSet struct {
	pools []*permits.Pool // canonical order, deduped, immutable after construction
}

// NewLimiterSet canonicalizes ls into a reusable [LimiterSet]. Duplicate limiters panic.
func NewLimiterSet(ls ...Limiter) LimiterSet {
	var pools []*permits.Pool
	for _, l := range ls {
		if l.pool == nil {
			continue // the zero (unlimited) Limiter contributes nothing
		}
		pools = insertPool(pools, l.pool)
	}
	return LimiterSet{pools: pools}
}

// WeightLimiterSet is the typed analogue of [LimiterSet]: a canonicalized bundle of
// [WeightLimiter] bindings, reusable across same-T ops via [Launcher.WithWeightLimiterSet].
// Each dispatch acquires a weight-weigh(value) permit from every member.
type WeightLimiterSet[T any] struct {
	bindings bindings[T] // canonical order, deduped, immutable after construction
}

// NewWeightLimiterSet canonicalizes wls into a reusable [WeightLimiterSet]. Duplicate
// weighted limiters panic.
func NewWeightLimiterSet[T any](wls ...WeightLimiter[T]) WeightLimiterSet[T] {
	return WeightLimiterSet[T]{bindings: bindings[T](nil).addWeightLimiters(wls...)}
}
