// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package omnipool_test

import (
	"strings"
	"testing"

	"github.com/petenewcomb/streampool/internal/omnipool"
)

// Reference counting is a property of the pool TYPE, not a capability discovered per object, so
// each builder rejects the other's types. These tests pin that both ways, plus the type identity
// that lets one signature accept a reflection-built and a trait-built reference-counted pool
// alike.

// tally is a reference-counted pooled type: it embeds a counter, which promotes RefCount.
type tally struct {
	omnipool.StrongRefCounter
	val int
}

func (t *tally) Reset() { t.val = 0 }

// stamp is a plain pooled type — no counter, no reference discipline.
type stamp struct{ val int }

// loose is reference-counted but provides no Reset, which a counted type must have: it cannot be
// byte-zeroed without destroying its counter.
type loose struct {
	omnipool.StrongRefCounter
}

// tallyTrait locates tally's counter the trait way, for the alias-identity check below.
type tallyTrait struct{}

func (tallyTrait) Make() *tally                          { return &tally{} }
func (tallyTrait) Reset(t *tally)                        { t.val = 0 }
func (tallyTrait) RefCount(t *tally) omnipool.RefCounter { return t.RefCount() }

// clip is a clean type pooled through a trait, with no reference counting.
type clip struct{ val int }

type clipTrait struct{}

func (clipTrait) Make() *clip   { return &clip{} }
func (clipTrait) Reset(c *clip) { c.val = 0 }

// countedClip and its trait are what ForTrait must turn away. They are a separate object type
// from clip so the two traited pools cannot collide in the shared registry.
type countedClip struct {
	rc  omnipool.StrongRefCounter
	val int
}

type countedClipTrait struct{}

func (countedClipTrait) Make() *countedClip   { return &countedClip{} }
func (countedClipTrait) Reset(c *countedClip) { c.val = 0 }
func (countedClipTrait) RefCount(c *countedClip) omnipool.RefCounter {
	return c.rc.RefCount()
}

func requirePanic(t *testing.T, want string, fn func()) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatalf("expected panic containing %q, got none", want)
		}
		if msg, ok := r.(string); !ok || !strings.Contains(msg, want) {
			t.Fatalf("expected panic containing %q, got %v", want, r)
		}
	}()
	fn()
}

func TestForRejectsRefCountedType(t *testing.T) {
	requirePanic(t, "use ForRefCounted", func() { omnipool.For[tally]() })
}

func TestForRefCountedRejectsPlainType(t *testing.T) {
	requirePanic(t, "use For", func() { omnipool.ForRefCounted[stamp]() })
}

func TestForRefCountedRequiresReset(t *testing.T) {
	requirePanic(t, "does not provide Reset()", func() { omnipool.ForRefCounted[loose]() })
}

func TestForTraitRejectsRefTrait(t *testing.T) {
	requirePanic(t, "use ForRefCountedTrait", func() { omnipool.ForTrait(countedClipTrait{}) })
}

// TestRefCountedBuildersAgreeOnType checks that both builders yield one type — the property
// [omnipool.AtomicRef]'s single pool parameter depends on. The type identity is now stated by
// the signatures themselves, so all that is left to check is that the two are nonetheless
// distinct INSTANCES: the registry keys reflection pools by object type and traited pools by
// trait type, so a type reachable both ways gets two pools.
func TestRefCountedBuildersAgreeOnType(t *testing.T) {
	reflectBuilt := omnipool.ForRefCounted[tally]()
	traitBuilt := omnipool.ForRefCountedTrait(tallyTrait{})
	if reflectBuilt == nil || traitBuilt == nil {
		t.Fatal("pools must not be nil")
	}
	if reflectBuilt == traitBuilt {
		t.Fatal("expected separate pool instances for the two builders")
	}
}

func TestPlainPoolRoundTrip(t *testing.T) {
	p := omnipool.For[stamp]()
	s := p.Get()
	s.val = 7
	if !p.Release(s) {
		t.Fatal("a plain pool must recycle on every Release")
	}
	if s.val != 0 {
		t.Fatalf("payload not zeroed on recycle: val=%d", s.val)
	}
}

func TestPlainTraitedPoolStillWorks(t *testing.T) {
	p := omnipool.ForTrait(clipTrait{})
	c := p.Get()
	c.val = 3
	if !p.Release(c) {
		t.Fatal("a plain traited pool must recycle on every Release")
	}
	if c.val != 0 {
		t.Fatalf("payload not cleared on recycle: val=%d", c.val)
	}
}
