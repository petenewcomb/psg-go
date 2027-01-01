// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package ctxpool_test

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

// noValues hides the values of the context that it wraps, so the context
// package starts a goroutine for each registration with it.
type noValues struct{ context.Context } //nolint:containedctx // a user's wrapper

func (noValues) Value(any) any { return nil }

// A context whose Done was called keeps its channel when it is idle, and is
// borrowed again only under the same channel.
func TestDone_KeepsTheContextUnderItsChannel(t *testing.T) {
	other, cancelOther := context.WithCancel(context.Background())
	defer cancelOther()
	v := 1
	for name, open := range map[string]func(context.Context) (context.Context, func()){
		"a user's channel": func(ctx context.Context) (context.Context, func()) { return ctx, func() {} },
		"an extent's channel": func(ctx context.Context) (context.Context, func()) {
			e := ints.WithExtent(ctx, &v)
			return e, func() { ints.Free(e) }
		},
	} {
		t.Run(name, func(t *testing.T) {
			user, cancel := context.WithCancel(context.Background())
			defer cancel()
			parent, end := open(user)
			c := ints.WithValue(parent, &v)
			done := c.Done()
			ints.Free(c) //nolint:contextcheck // c is from ints
			require.Equal(t, done, c.Done())
			require.NoError(t, c.Err())
			for range 100 {
				o := ints.WithValue(other, &v)
				require.NotSame(t, c, o)
				t.Cleanup(func() { ints.Free(o) })
			}
			require.Same(t, c, ints.WithValue(parent, &v))
			require.Equal(t, done, c.Done())
			ints.Free(c) //nolint:contextcheck // c is from ints
			end()
			if name == "a user's channel" {
				cancel()
			}
			<-done
			require.Error(t, c.Err())
		})
	}
}

func TestDone_ALateReaderNeedsAnError(t *testing.T) {
	v := 1
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for i := range 300 {
				user, cancel := context.WithCancel(context.Background())
				e := ints.WithExtent(user, &v)
				for range 10 {
					c := ints.WithValue(e, &v)
					if i%2 == 0 {
						context.AfterFunc(noValues{c}, func() {})
					} else {
						_, stop := context.WithCancel(noValues{c})
						stop()
					}
					ints.Free(c)
				}
				ints.Free(e)
				cancel()
			}
		})
	}
	wg.Wait()
}

func TestDone_Allocs(t *testing.T) {
	user, cancel := context.WithCancel(context.Background())
	defer cancel()
	v := 1
	e := ints.WithExtent(user, &v)
	defer ints.Free(e)
	for name, parent := range map[string]context.Context{"user": user, "extent": e} {
		require.Zero(t, testing.AllocsPerRun(100, func() {
			c := ints.WithValue(parent, &v)
			_ = c.Done()
			ints.Free(c)
		}), name)
	}
}
