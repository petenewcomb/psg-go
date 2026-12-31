// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package omnipool_test

import (
	"sync"
	"sync/atomic"
	"testing"

	"github.com/petenewcomb/streampool/internal/omnipool"
)

// token is a reference-counted pooled type carrying a population tag, which is what the
// concurrent test below uses to catch a load that pinned the wrong object.
type token struct {
	omnipool.StrongRefCounter
	pop int
}

func (t *token) Reset() { t.pop = 0 }

func tokenPool() *omnipool.RefCountedPool[token] { return omnipool.ForRefCounted[token]() }

func TestAtomicRefStoreLoadClear(t *testing.T) {
	p := tokenPool()
	var slot omnipool.AtomicRef[token]

	if !slot.Empty() {
		t.Fatal("zero AtomicRef must be empty")
	}
	if got := slot.LoadAndRef(p); got != nil {
		t.Fatalf("Load of an empty slot must be nil, got %p", got)
	}

	obj := p.Get() // owner reference
	obj.pop = 1
	slot.StoreAndRef(p, obj) // slot's own reference; owner's still held

	if slot.Empty() {
		t.Fatal("slot must not be empty after Store")
	}
	got := slot.LoadAndRef(p) // a third reference, ours
	if got != obj {
		t.Fatalf("Load returned %p, want %p", got, obj)
	}

	// Dropping the owner and our loaded reference must not recycle: the slot still holds one.
	p.Release(obj)
	if p.Release(got) {
		t.Fatal("recycled while the slot still held a reference")
	}
	if obj.pop != 1 {
		t.Fatalf("payload cleared early: pop=%d", obj.pop)
	}

	// The slot's reference is the last one.
	slot.Clear(p)
	if !slot.Empty() {
		t.Fatal("slot must be empty after Clear")
	}
	if obj.pop != 0 {
		t.Fatalf("payload not cleared on recycle: pop=%d", obj.pop)
	}
}

func TestAtomicRefStoreReleasesDisplaced(t *testing.T) {
	p := tokenPool()
	var slot omnipool.AtomicRef[token]

	first := p.Get()
	first.pop = 1
	slot.StoreAndRef(p, first)
	p.Release(first) // slot is now the only holder

	second := p.Get()
	second.pop = 2
	slot.StoreAndRef(p, second)
	if first.pop != 0 {
		t.Fatalf("displaced object not recycled by Store: pop=%d", first.pop)
	}

	slot.Clear(p)
	p.Release(second)
}

func TestAtomicRefTakeTransfersOwnership(t *testing.T) {
	p := tokenPool()
	var slot omnipool.AtomicRef[token]

	obj := p.Get()
	obj.pop = 1
	slot.StoreAndRef(p, obj)
	p.Release(obj) // slot holds the only reference

	taken := slot.Take()
	if taken != obj {
		t.Fatalf("Take returned %p, want %p", taken, obj)
	}
	if !slot.Empty() {
		t.Fatal("slot must be empty after Take")
	}
	if obj.pop != 1 {
		t.Fatal("Take must not release: the reference moves to the caller")
	}
	if !p.Release(taken) {
		t.Fatal("the taken reference must be the last one")
	}
	if slot.Take() != nil {
		t.Fatal("Take on an empty slot must be nil")
	}
}

func TestAtomicRefAdoptConsumesCallersReference(t *testing.T) {
	p := tokenPool()
	var slot omnipool.AtomicRef[token]

	first := p.Get()
	first.pop = 1
	slot.Adopt(p, first) // the owner reference now belongs to the slot

	second := p.Get()
	second.pop = 2
	slot.Adopt(p, second)
	if first.pop != 0 {
		t.Fatalf("displaced object not recycled by Adopt: pop=%d", first.pop)
	}

	slot.Clear(p)
	if second.pop != 0 {
		t.Fatalf("adopted object not recycled by Clear: pop=%d", second.pop)
	}
}

// TestAtomicRefConcurrentLoadAgainstChurn is the real test of the validating load. Two writers
// each own a slot and repeatedly replace its target with a freshly obtained object, releasing
// their own reference immediately so the displaced object's last reference is the slot's — which
// means every replacement recycles an object while readers may be mid-load on it. Readers loop
// loading and releasing.
//
// The check that catches a load landing on the wrong object is the population tag: writer 0
// stamps every object it installs with 1, writer 1 with 2, and both draw from the same pool, so
// an object recycled out from under a reader can come back stamped by the other writer. A reader
// that ever sees the other population — or a zero, meaning it pinned an object sitting recycled
// in the pool — has been handed a stranger. Run with -race for the rest.
func TestAtomicRefConcurrentLoadAgainstChurn(t *testing.T) {
	const (
		writers    = 2
		readers    = 6
		iterations = 20000
	)
	p := tokenPool()
	slots := make([]*omnipool.AtomicRef[token], writers)
	for i := range slots {
		slots[i] = &omnipool.AtomicRef[token]{}
	}

	var stop atomic.Bool
	var strangers atomic.Int64
	var loads atomic.Int64
	var writersDone, wg sync.WaitGroup

	for w := range writers {
		writersDone.Add(1)
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer writersDone.Done()
			// On one processor the readers may not run until a writer is preempted, so
			// the churn goes on until there was a load in it.
			for i := 0; i < iterations || loads.Load() == 0; i++ {
				obj := p.Get()
				obj.pop = w + 1
				slots[w].Adopt(p, obj) // hand over the owner reference; displaced one recycles
			}
		}()
	}
	go func() {
		writersDone.Wait()
		stop.Store(true)
	}()

	for r := range readers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			slot := slots[r%writers]
			want := r%writers + 1
			for !stop.Load() {
				obj := slot.LoadAndRef(p)
				if obj == nil {
					continue
				}
				if obj.pop != want {
					strangers.Add(1)
				}
				loads.Add(1)
				p.Release(obj)
			}
		}()
	}

	wg.Wait()
	for _, slot := range slots {
		slot.Clear(p)
	}

	if n := strangers.Load(); n != 0 {
		t.Fatalf("%d loads returned an object the slot did not hold", n)
	}
	t.Logf("%d successful loads against at least %d replacements", loads.Load(), writers*iterations)
}
