// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package omnipool_test

import (
	"testing"

	"github.com/petenewcomb/streampool/internal/omnipool"
)

// meter is a CLEAN pooled type — it holds its counter as a named field and carries NO
// pool/refcount methods of its own. Its trait maps it to that counter, so a [TraitedPool] drives
// the reference lifecycle without meter exposing anything — and, because the counter is a128, it
// can still back a WeakRef via NewTraitedWeakRef (which locates the counter through the trait). This
// is the a128 variant.
type meter struct {
	gc  omnipool.WeakRefCounter
	val int
}

type meterTrait struct{}

func (meterTrait) Make() *meter                          { return &meter{} }
func (meterTrait) Reset(m *meter)                        { m.val = 0 }
func (meterTrait) RefCount(m *meter) omnipool.RefCounter { return m.gc.RefCount() }

// dial is the a64 analogue: a clean type whose trait maps it to a plain [StrongRefCounter].
type dial struct {
	rc  omnipool.StrongRefCounter
	val int
}

type dialTrait struct{}

func (dialTrait) Make() *dial                          { return &dial{} }
func (dialTrait) Reset(d *dial)                        { d.val = 0 }
func (dialTrait) RefCount(d *dial) omnipool.RefCounter { return d.rc.RefCount() }

func TestRefCountedTraitPool_WeakRefCounter(t *testing.T) {
	p := omnipool.ForRefCountedTrait(meterTrait{})

	m := p.Get() // refs = 1 (owner)
	m.val = 5

	p.AddRef(m)   // refs = 2 (pool-mediated, via the trait's RefCount accessor)
	m.gc.AddRef() // refs = 3 (direct, since we happen to hold the field here)

	p.Release(m) // refs = 2, no recycle
	p.Release(m) // refs = 1, no recycle
	if m.val != 5 {
		t.Fatalf("reset before last release: val=%d, want 5", m.val)
	}
	p.Release(m) // refs = 0 -> recycle, gen bumped, Reset ran
	if m.val != 0 {
		t.Fatalf("payload not cleared on recycle: val=%d", m.val)
	}
}

// A trait-managed CLEAN type (no accessor method on the object) can still back a WeakRef, minted
// through the trait — the whole point of NewTraitedWeakRef. Exercises all three trait-managed ref
// ops with no pool call and no accessor on meter.
func TestRefCountedTraitPool_TraitWeakRef(t *testing.T) {
	p := omnipool.ForRefCountedTrait(meterTrait{})

	m := p.Get() // refs = 1 (owner)
	m.val = 7

	h := omnipool.NewTraitedWeakRef(meterTrait{}, m) // weak, +0
	if !h.Valid() {
		t.Fatal("a weak reference to a live object should be Valid")
	}
	omnipool.TraitedAddRef(meterTrait{}, m) // refs = 2, pool-free strong clone via the trait

	got, ok := h.Get() // refs = 3, upgrade succeeds
	if !ok || got != m {
		t.Fatalf("WeakRef.Get on live object: got (%v,%v), want (%p,true)", got, ok, m)
	}

	p.Release(m) // refs = 2
	p.Release(m) // refs = 1
	p.Release(m) // refs = 0 -> recycle, gen bumped
	if h.Valid() {
		t.Fatal("weak reference should be invalid after the object was recycled")
	}
	if _, ok := h.Get(); ok {
		t.Fatal("WeakRef.Get after recycle should fail (stale generation)")
	}
}

func TestRefCountedTraitPool_StrongRefCounter(t *testing.T) {
	p := omnipool.ForRefCountedTrait(dialTrait{})

	d := p.Get() // refs = 1
	d.val = 9
	p.AddRef(d) // refs = 2

	p.Release(d) // refs = 1, no recycle
	if d.val != 9 {
		t.Fatalf("reset before last release: val=%d, want 9", d.val)
	}
	p.Release(d) // refs = 0 -> recycle
	if d.val != 0 {
		t.Fatalf("payload not cleared on recycle: val=%d", d.val)
	}
}
