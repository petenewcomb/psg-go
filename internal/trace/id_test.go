// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package trace

import (
	"sync"
	"testing"
)

func TestNewIDUniqueAcrossGoroutines(t *testing.T) {
	const goroutines, perGoroutine = 16, 10000
	ids := make([][]ID, goroutines)
	var wg sync.WaitGroup
	for g := range ids {
		wg.Go(func() {
			ids[g] = make([]ID, perGoroutine)
			for i := range ids[g] {
				ids[g][i] = NewID()
			}
		})
	}
	wg.Wait()
	seen := make(map[ID]struct{}, goroutines*perGoroutine)
	for _, gs := range ids {
		for _, id := range gs {
			if id == 0 {
				t.Fatal("NewID returned 0")
			}
			if _, dup := seen[id]; dup {
				t.Fatalf("NewID returned %v twice", id)
			}
			seen[id] = struct{}{}
		}
	}
}

func TestIDString(t *testing.T) {
	id := ID(3<<idCountBits | 7)
	if got, want := id.String(), "3.7"; got != want {
		t.Fatalf("String() = %q, want %q", got, want)
	}
}
