// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package ctxpool_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/petenewcomb/streampool/internal/ctxpool"
)

type userKey struct{}

var ints = ctxpool.For[int]()

func ptr(v int) *int { return &v }

func TestWithValue_CarriesTheValueAndItsParent(t *testing.T) {
	chk := require.New(t)
	parent, cancel := context.WithTimeout(context.WithValue(context.Background(), userKey{}, "user"), time.Hour)
	defer cancel()
	v := ptr(1)
	c := ints.WithValue(parent, v)
	defer ints.Free(c)

	chk.Same(v, ints.Value(c))
	chk.Equal("user", c.Value(userKey{}))
	want, _ := parent.Deadline()
	have, ok := c.Deadline()
	chk.True(ok)
	chk.Equal(want, have)
	chk.NoError(c.Err())
}

func TestValue_TheNearestWins(t *testing.T) {
	chk := require.New(t)
	chk.Nil(ints.Value(context.Background()))

	outer := ints.WithValue(context.Background(), ptr(1))
	defer ints.Free(outer)
	between := context.WithValue(outer, userKey{}, "user")
	chk.Equal(1, *ints.Value(between))
	inner := ints.WithValue(between, ptr(2))
	defer ints.Free(inner)
	chk.Equal(2, *ints.Value(inner))
	chk.Equal("user", inner.Value(userKey{}))
}

// A child under other children sees the values, the deadline and the cancellation
// of the user context above them all.
func TestWithValue_UnderAChild(t *testing.T) {
	chk := require.New(t)
	user, cancel := context.WithTimeout(context.WithValue(context.Background(), userKey{}, "user"), time.Hour)
	defer cancel()
	outer := ints.WithValue(user, ptr(1))
	defer ints.Free(outer)
	middle := ints.WithValue(outer, ptr(2))
	defer ints.Free(middle)
	inner := ints.WithValue(middle, ptr(3))
	defer ints.Free(inner)

	chk.Equal("user", inner.Value(userKey{}))
	want, _ := user.Deadline()
	have, ok := inner.Deadline()
	chk.True(ok)
	chk.Equal(want, have)
	chk.NoError(inner.Err())
	cancel()
	chk.ErrorIs(inner.Err(), context.Canceled)
}

// A parent's cancel reaches a child and the contexts that the standard library
// derives from it, with its cause, as if the child were the library's own.
func TestWithValue_TheParentsCancelReachesTheChild(t *testing.T) {
	chk := require.New(t)
	parent, cancel := context.WithCancelCause(context.Background())
	c := ints.WithValue(parent, ptr(1))
	defer ints.Free(c)
	derived, stop := context.WithCancel(c)
	defer stop()
	cause := errors.New("the caller stops")
	cancel(cause)
	// No wait: the library cancels the contexts below one of its own at once.
	for _, ctx := range []context.Context{c, derived} {
		chk.ErrorIs(ctx.Err(), context.Canceled)
		chk.ErrorIs(context.Cause(ctx), cause)
	}
}

// A context that is used again has nothing left of its earlier parent.
func TestWithValue_AUsedContextTakesItsNewParent(t *testing.T) {
	chk := require.New(t)
	cancelled, cancel := context.WithCancel(context.WithValue(context.Background(), userKey{}, "old"))
	cancel()
	for range 100 {
		ints.Free(ints.WithValue(cancelled, ptr(1)))
		c := ints.WithValue(context.Background(), ptr(2))
		chk.NoError(c.Err())
		chk.Nil(c.Done())
		chk.Nil(c.Value(userKey{}))
		ints.Free(c)
	}
}

// idle returns a freed context that no other borrower can get.
func idle(parent context.Context) context.Context {
	pool := ctxpool.For[struct{ onlyHere int }]()
	c := pool.WithValue(parent, new(struct{ onlyHere int }))
	pool.Free(c)
	return c
}

// An idle context is cancelled, with a cause that says why.
func TestFree_AnIdleContextIsCancelled(t *testing.T) {
	chk := require.New(t)
	c := idle(context.WithValue(context.Background(), userKey{}, "user"))

	<-c.Done()
	chk.Equal(context.Canceled, c.Err())
	chk.Equal(ctxpool.ErrExtentEnded, context.Cause(c))
	chk.Nil(c.Value(userKey{}))

	derived, stop := context.WithCancel(c)
	defer stop()
	chk.Equal(context.Canceled, derived.Err())
	chk.Equal(ctxpool.ErrExtentEnded, context.Cause(derived))
}

func TestFree_TheValueIsGone(t *testing.T) {
	c := ints.WithValue(context.Background(), ptr(1))
	ints.Free(c)
	require.Nil(t, ints.Value(c))
}

// The timer of a derived context that nobody cancelled reads its parent from a
// goroutine of the runtime, after the parent's Free.
func TestFree_BeforeAForgottenTimerFires(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	var last context.Context
	for range 1000 {
		c := ints.WithValue(parent, ptr(1))
		ctx, cancel := context.WithTimeout(c, time.Millisecond) //nolint:gosec // the mistake under test
		_ = cancel
		last = ctx
		ints.Free(c)
	}
	<-last.Done()
	require.ErrorIs(t, last.Err(), context.DeadlineExceeded)
	time.Sleep(20 * time.Millisecond) // for the other timers
}

// Holders may call every method while the context is freed and borrowed again.
func TestFree_HoldersMayStillCall(t *testing.T) {
	user, cancel := context.WithCancel(context.WithValue(context.Background(), userKey{}, "user"))
	defer cancel()
	nested := ints.WithValue(context.Background(), ptr(0))
	defer ints.Free(nested)
	parents := []context.Context{context.Background(), user, nested}
	c := ints.WithValue(user, ptr(1))
	ints.Free(c)

	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				_, _ = c.Deadline()
				_ = c.Done()
				_ = c.Err()
				_ = c.Value(userKey{})
				_ = context.Cause(c)
				if v := ints.Value(c); v != nil && *v < 0 {
					t.Error("a value that no borrower set")
				}
				_ = c.(interface{ String() string }).String()
			}
		})
	}
	for i := range 20000 {
		ints.Free(ints.WithValue(parents[i%len(parents)], ptr(i)))
	}
	close(stop)
	wg.Wait()
}

// foreign has a Done channel that is not the context package's.
type foreign struct {
	context.Context //nolint:containedctx // a context of a foreign type
	done            chan struct{}
}

func (f *foreign) Done() <-chan struct{} { return f.done }
func (f *foreign) Err() error {
	select {
	case <-f.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

// The context package keeps no child to call later: a registration that nobody
// stops outlives its child, which then has another borrower.
func TestFree_BeforeAForeignParentEnds(t *testing.T) {
	chk := require.New(t)
	f := &foreign{context.WithValue(context.Background(), userKey{}, "user"), make(chan struct{})}
	var ran sync.WaitGroup
	register := func(ctx context.Context) {
		ran.Add(1)
		context.AfterFunc(ctx, ran.Done)
	}
	for range 100 {
		c := ints.WithValue(f, ptr(1))
		nested := ints.WithValue(c, ptr(2))
		chk.Equal("user", nested.Value(userKey{}))
		register(c)
		register(context.WithValue(nested, userKey{}, "layer"))
		ints.Free(nested)
		ints.Free(c)
	}
	held := ints.WithValue(f, ptr(3))
	defer ints.Free(held)
	for range 100 {
		ints.WithValue(context.Background(), ptr(4)) // the next borrower, for good
	}
	close(f.done)
	ran.Wait()
	<-held.Done()
	chk.Equal(context.DeadlineExceeded, held.Err())
	chk.Equal(context.DeadlineExceeded, context.Cause(held))
}

// No parent costs an allocation, also one that is new at each use.
func TestWithValue_Allocs(t *testing.T) {
	if raceEnabled {
		t.Skip("sync.Pool drops items at random under the race detector")
	}
	parents := make([]context.Context, 2000)
	for i := range parents {
		parents[i] = context.WithValue(context.Background(), userKey{}, i)
	}
	value, i := new(int), 0
	require.Zero(t, testing.AllocsPerRun(len(parents)-1, func() {
		c := ints.WithValue(parents[i], value)
		ints.Free(ints.WithValue(c, value))
		ints.Free(c)
		i++
	}))
}
