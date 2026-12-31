// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/petenewcomb/streampool"
	"github.com/stretchr/testify/require"
)

// TestFlowValuePropagates covers the core path-scoped propagation along a
// full causal chain: top-level scope → launcher body → sub-wave body
// (cross-wave dispatch) → skim handler driven from the body.
func TestFlowValuePropagates(t *testing.T) {
	const reqID = "req-42"
	chk := require.New(t)
	requestID := streampool.NewFlowKey[string]()

	var sawBody, sawNested, sawSkim atomic.Value
	inPool(t, context.Background(), func(ctx context.Context) {
		wave := streampool.NewWave(ctx)

		collector := streampool.NewSkimmer(streampool.HandlerFunc[int](
			func(ctx context.Context, _ int, err error) error {
				if err != nil {
					return err
				}
				v, ok := requestID.From(ctx)
				sawSkim.Store([2]any{v, ok})
				return nil
			},
		))

		inner := streampool.NewFnLauncher(func(ctx context.Context, _ int, err error) error {
			if err != nil {
				return err
			}
			v, ok := requestID.From(ctx)
			sawNested.Store([2]any{v, ok})
			return collector.Submit(ctx, 1) // ambient: lands in the sub-wave
		})

		outer := streampool.NewFnLauncher(func(ctx context.Context, _ int, err error) error {
			if err != nil {
				return err
			}
			v, ok := requestID.From(ctx)
			sawBody.Store([2]any{v, ok})
			// Nested work goes to a sub-wave of a pool the body opens and drains.
			return streampool.WithPool(ctx, func(ctx context.Context) error {
				sub := streampool.NewWave(ctx)
				if err := inner.In(sub).Submit(ctx, 0); err != nil {
					return err
				}
				return sub.Drain(ctx)
			})
		})

		err := streampool.WithFlow(ctx, func(ctx context.Context) error {
			if err := outer.In(wave).Submit(ctx, 0); err != nil {
				return err
			}
			return wave.Drain(ctx)
		}, requestID.Value(reqID))
		chk.NoError(err)
	})

	chk.Equal([2]any{reqID, true}, sawBody.Load(), "launcher body")
	chk.Equal([2]any{reqID, true}, sawNested.Load(), "sub-wave body")
	chk.Equal([2]any{reqID, true}, sawSkim.Load(), "skim handler")
}

// TestFlowAbsent covers the truthful-absence cases: a never-stamped ctx, a
// dispatch outside any registering scope, and the zero key.
func TestFlowAbsent(t *testing.T) {
	chk := require.New(t)
	key := streampool.NewFlowKey[string]()
	tag := streampool.NewFlowTag()

	// Never-stamped ctx.
	_, ok := key.From(context.Background())
	chk.False(ok)
	chk.False(tag.InFlow(context.Background()))

	// Zero identities read absent, never panic.
	var zeroKey streampool.FlowKey[string]
	var zeroTag streampool.FlowTag
	_, ok = zeroKey.From(context.Background())
	chk.False(ok)
	chk.False(zeroTag.InFlow(context.Background()))

	// A body dispatched outside any scope reads absent.
	var sawOK atomic.Bool
	sawOK.Store(true)
	inPool(t, context.Background(), func(ctx context.Context) {
		wave := streampool.NewWave(ctx)
		task := streampool.NewTaskLauncher(func(ctx context.Context) error {
			_, ok := key.From(ctx)
			sawOK.Store(ok)
			return nil
		})
		chk.NoError(task.In(wave).Start(ctx))
		chk.NoError(wave.Drain(ctx))
	})
	chk.False(sawOK.Load())
}

// TestWithFlowDegenerate: zero options must pass the ctx through untouched
// and return the body's error verbatim.
func TestWithFlowDegenerate(t *testing.T) {
	chk := require.New(t)
	type ctxKey struct{}
	base := context.WithValue(context.Background(), ctxKey{}, "x")
	err := streampool.WithFlow(base, func(ctx context.Context) error {
		chk.Equal(base, ctx, "zero-opt WithFlow must degenerate to body(ctx)")
		return context.DeadlineExceeded
	})
	chk.ErrorIs(err, context.DeadlineExceeded)
}

// TestWithFlowShadowing: a nested scope re-registering a key shadows the
// outer value for its extent; the outer scope is unaffected after it returns
// (rider sets are immutable snapshots).
func TestWithFlowShadowing(t *testing.T) {
	chk := require.New(t)
	key := streampool.NewFlowKey[string]()

	err := streampool.WithFlow(context.Background(), func(outerCtx context.Context) error {
		v, ok := key.From(outerCtx)
		chk.True(ok)
		chk.Equal("outer", v)

		err := streampool.WithFlow(outerCtx, func(innerCtx context.Context) error {
			v, ok := key.From(innerCtx)
			chk.True(ok)
			chk.Equal("inner", v)
			return nil
		}, key.Value("inner"))
		chk.NoError(err)

		// The outer ctx still reads the outer value after the inner scope.
		v, ok = key.From(outerCtx)
		chk.True(ok)
		chk.Equal("outer", v)
		return nil
	}, key.Value("outer"))
	chk.NoError(err)
}

// TestWithFlowInsideBody: opening a scope inside a body (the clone path) —
// the scope is transparent to wave resolution (ambient dispatch still works)
// and adds its rider to work dispatched within.
func TestWithFlowInsideBody(t *testing.T) {
	chk := require.New(t)
	key := streampool.NewFlowKey[int]()

	var saw atomic.Value
	inPool(t, context.Background(), func(ctx context.Context) {
		wave := streampool.NewWave(ctx)

		inner := streampool.NewTaskLauncher(func(ctx context.Context) error {
			v, ok := key.From(ctx)
			saw.Store([2]any{v, ok})
			return nil
		})

		outer := streampool.NewTaskLauncher(func(ctx context.Context) error {
			return streampool.WithFlow(ctx, func(ctx context.Context) error {
				// Dispatch through the scope meta into a sub-wave of a pool the
				// body opens and drains.
				return streampool.WithPool(ctx, func(ctx context.Context) error {
					sub := streampool.NewWave(ctx)
					if err := inner.In(sub).Start(ctx); err != nil {
						return err
					}
					return sub.Drain(ctx)
				})
			}, key.Value(7))
		})

		chk.NoError(outer.In(wave).Start(ctx))
		chk.NoError(wave.Drain(ctx))
	})
	chk.Equal([2]any{7, true}, saw.Load())
}

// TestFlowFlushSeesEnclosing: a flush sees the values around its pool, and not those
// around the wave or of an item, also if the instance has only one.
func TestFlowFlushSeesEnclosing(t *testing.T) {
	const itemValue = "item-x"
	for _, tc := range []struct {
		name string
		// deadline returned by Accumulate: zero → flushed by the drain sweep;
		// already-past → flushed inline on the accumulate ctx.
		plan streampool.FlushPlan
	}{
		{"drain sweep flush", streampool.FlushAtClose()},
		{"inline past-deadline flush", streampool.FlushAt(time.Now())},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chk := require.New(t)
			driverKey := streampool.NewFlowKey[string]()
			poolKey := streampool.NewFlowKey[string]()
			perItem := streampool.NewFlowKey[string]()

			var accDriver, accItem, flushDriver, flushItem, flushPool atomic.Value
			inFlowPool(t, func(ctx context.Context) {
				wave := streampool.NewWave(ctx)

				aggregator := streampool.NewMultiFunnel(streampool.NewAccumulatorFactory(func() streampool.Accumulator[int] {
					return streampool.NewAccumulator(
						func(ctx context.Context, _ int, err error) (streampool.FlushPlan, error) {
							if err != nil {
								return streampool.FlushPlan{}, err
							}
							dv, dok := driverKey.From(ctx)
							iv, iok := perItem.From(ctx)
							accDriver.Store([2]any{dv, dok})
							accItem.Store([2]any{iv, iok})
							return tc.plan, nil
						},
						func(ctx context.Context) error {
							dv, dok := driverKey.From(ctx)
							iv, iok := perItem.From(ctx)
							flushDriver.Store([2]any{dv, dok})
							flushItem.Store([2]any{iv, iok})
							pv, pok := poolKey.From(ctx)
							flushPool.Store([2]any{pv, pok})
							return nil
						},
					)
				})).In(wave)

				// A launcher on the funnel's OWN wave: its body opens a per-item scope
				// (running inside that wave) and submits to the funnel.
				launcher := streampool.NewTaskLauncher(func(ctx context.Context) error {
					return streampool.WithFlow(ctx, func(ctx context.Context) error {
						return aggregator.Submit(ctx, 1)
					}, perItem.Value(itemValue))
				})

				err := streampool.WithFlow(ctx, func(ctx context.Context) error {
					if err := launcher.In(wave).Start(ctx); err != nil {
						return err
					}
					return wave.Drain(ctx)
				}, driverKey.Value("req-9"))
				chk.NoError(err)
			}, poolKey.Value("p"))

			chk.Equal([2]any{"req-9", true}, accDriver.Load(), "accumulate sees the driver value")
			chk.Equal([2]any{itemValue, true}, accItem.Load(), "accumulate sees its per-item value")
			chk.Equal([2]any{"", false}, flushDriver.Load(), "the flush does not see the driver value")
			chk.Equal([2]any{"", false}, flushItem.Load(), "nor that of its one item")
			chk.Equal([2]any{"p", true}, flushPool.Load(), "the flush sees the pool's value")
		})
	}
}

// inFlowPool is inPool within a [streampool.WithFlow].
func inFlowPool(t *testing.T, fn func(ctx context.Context), opts ...streampool.FlowOption) {
	t.Helper()
	require.NoError(t, streampool.WithFlow(context.Background(), func(ctx context.Context) error {
		inPool(t, ctx, fn)
		return nil
	}, opts...))
}

// TestFlowZeroIdentityPanics: registration on a zero (unminted) identity is a
// bug and panics; reads never do (covered in TestFlowAbsent).
func TestFlowZeroIdentityPanics(t *testing.T) {
	chk := require.New(t)
	var zeroKey streampool.FlowKey[string]
	chk.PanicsWithValue(
		"streampool: Value called on a zero FlowKey; mint with NewFlowKey",
		func() { _ = zeroKey.Value("x") },
	)
	chk.Panics(func() {
		_ = streampool.WithFlow(context.Background(),
			func(context.Context) error { return nil },
			streampool.FlowOption{})
	})
}

// TestWithFlowNilBodyPanics: a nil body is a bug at the call site.
func TestWithFlowNilBodyPanics(t *testing.T) {
	require.New(t).Panics(func() {
		_ = streampool.WithFlow(context.Background(), nil)
	})
}

// ─── CP-F2: follow-ups ───────────────────────────────────────────────────────

// TestFollowUpFiresAtScopeExit: work drained inside the scope means the scope
// ref is the last carrier — the follow-up fires inline at WithFlow return,
// after the drain, exactly once.
func TestFollowUpFiresAtScopeExit(t *testing.T) {
	chk := require.New(t)
	checkout := streampool.NewFlowTag()

	var fires atomic.Int32
	var bodyRan atomic.Bool
	var firedBeforeReturn bool

	task := streampool.NewTaskLauncher(func(ctx context.Context) error {
		bodyRan.Store(true)
		return nil
	})

	inPool(t, context.Background(), func(ctx context.Context) {
		wave := streampool.NewWave(ctx)
		err := streampool.WithFlow(ctx, func(ctx context.Context) error {
			if err := task.In(wave).Start(ctx); err != nil {
				return err
			}
			if err := wave.Drain(ctx); err != nil {
				return err
			}
			chk.EqualValues(0, fires.Load(), "must not fire while the scope holds its ref")
			return nil
		}, checkout.FollowUpFn(func(context.Context) error { fires.Add(1); return nil }))
		firedBeforeReturn = fires.Load() == 1
		chk.NoError(err)
	})
	chk.True(bodyRan.Load())
	chk.True(firedBeforeReturn, "scope exit is the last release — fires inline at return")
	chk.EqualValues(1, fires.Load())
}

// TestFollowUpEmptyScope: a scope that dispatches nothing fires at return.
func TestFollowUpEmptyScope(t *testing.T) {
	chk := require.New(t)
	tag := streampool.NewFlowTag()
	var fires atomic.Int32
	err := streampool.WithFlow(context.Background(), func(ctx context.Context) error {
		chk.True(tag.InFlow(ctx), "registration marks presence")
		return nil
	}, tag.FollowUpFn(func(context.Context) error { fires.Add(1); return nil }))
	chk.NoError(err)
	chk.EqualValues(1, fires.Load())
}

// TestFollowUpFiresAfterAsyncCompletion: work still in flight at scope exit
// keeps the instance alive; the last item's completion fires the follow-up on
// an executor worker (the scheduler-routed path).
//
//nolint:contextcheck // some ctxs here are rooted at context.Background(), outside the pool, on purpose
func TestFollowUpFiresAfterAsyncCompletion(t *testing.T) {
	chk := require.New(t)
	tag := streampool.NewFlowTag()

	release := make(chan struct{})
	fired := make(chan struct{})

	task := streampool.NewTaskLauncher(func(ctx context.Context) error {
		<-release
		return nil
	})

	inPool(t, context.Background(), func(ctx context.Context) {
		wave := streampool.NewWave(ctx)
		err := streampool.WithFlow(context.Background(), func(ctx context.Context) error {
			return task.In(wave).Start(ctx)
		}, tag.FollowUpFn(func(context.Context) error { close(fired); return nil }))
		chk.NoError(err)

		select {
		case <-fired:
			t.Fatal("fired while the dispatched body still held its ref")
		case <-time.After(10 * time.Millisecond):
		}

		close(release)
		select {
		case <-fired:
		case <-time.After(5 * time.Second):
			t.Fatal("follow-up did not fire after the last carrier completed")
		}
		chk.NoError(wave.Drain(ctx))
	})
}

// TestFollowUpFiresOnce: a follow-up fires exactly once at its end. Its own
// rider is peeled inside the body (InFlow reads false), so async work it
// dispatches does NOT re-fire it — re-extending under its identity would be an
// explicit re-stamp.
//
//nolint:contextcheck // some ctxs here are rooted at context.Background(), outside the pool, on purpose
func TestFollowUpFiresOnce(t *testing.T) {
	chk := require.New(t)
	tag := streampool.NewFlowTag()

	var fires atomic.Int32
	release := make(chan struct{})
	inPool(t, context.Background(), func(ctx context.Context) {
		extWave := streampool.NewWave(ctx)

		extTask := streampool.NewTaskLauncher(func(ctx context.Context) error {
			<-release
			return nil
		})

		err := streampool.WithFlow(context.Background(), func(ctx context.Context) error {
			return nil // empty scope: fires at return
		}, tag.FollowUpFn(func(ctx context.Context) error {
			fires.Add(1)
			chk.False(tag.InFlow(ctx), "the follow-up's own rider is peeled inside the body")
			// Dispatch async work — it does not carry the tag, so it cannot re-fire.
			return extTask.In(extWave).Start(ctx)
		}))
		chk.NoError(err)
		chk.EqualValues(1, fires.Load(), "fires once, inline at scope exit")

		close(release)
		chk.NoError(extWave.Drain(ctx))
	})
	time.Sleep(50 * time.Millisecond) // settle: no second fire may arrive
	chk.EqualValues(1, fires.Load(), "the extension did not re-fire the follow-up")
}

// TestFollowUpNestedCoupling: an inner (later-registered) follow-up that extends
// the flow holds the outer follow-up open until the extension drains — defer-
// style LIFO nesting. The inner fires first (inline at scope exit); the outer
// fires only after the inner's async extension completes.
//
//nolint:contextcheck // some ctxs here are rooted at context.Background(), outside the pool, on purpose
func TestFollowUpNestedCoupling(t *testing.T) {
	chk := require.New(t)
	outer := streampool.NewFlowTag()
	inner := streampool.NewFlowTag()

	release := make(chan struct{})
	var extDone atomic.Bool
	inPool(t, context.Background(), func(ctx context.Context) {
		extWave := streampool.NewWave(ctx)
		extTask := streampool.NewTaskLauncher(func(ctx context.Context) error {
			<-release
			extDone.Store(true)
			return nil
		})

		var innerFired, outerAfterExt atomic.Bool
		outerFired := make(chan struct{})
		err := streampool.WithFlow(context.Background(), func(ctx context.Context) error {
			return nil
		},
			outer.FollowUpFn(func(context.Context) error {
				outerAfterExt.Store(extDone.Load())
				close(outerFired)
				return nil
			}),
			inner.FollowUpFn(func(ctx context.Context) error {
				innerFired.Store(true)
				chk.True(outer.InFlow(ctx), "inner fn sees the enclosing outer rider")
				chk.False(inner.InFlow(ctx), "inner's own rider is peeled")
				// Extend under the enclosing set (outer still present): the extension
				// references outer, holding it open until it drains.
				return extTask.In(extWave).Start(ctx)
			}),
		)
		chk.NoError(err)
		chk.True(innerFired.Load(), "inner fires inline at scope exit")
		select {
		case <-outerFired:
			t.Fatal("outer fired before the inner's extension drained")
		default:
		}

		close(release)
		chk.NoError(extWave.Drain(ctx))
		select {
		case <-outerFired:
		case <-time.After(5 * time.Second):
			t.Fatal("outer follow-up did not fire after the extension drained")
		}
		chk.True(outerAfterExt.Load(), "outer fired only after the extension completed")
	})
}

// TestFollowUpInlineErrors: follow-ups firing inline at scope exit join their
// errors into WithFlow's return — body error FIRST, then follow-ups in LIFO
// (innermost-first) order.
func TestFollowUpInlineErrors(t *testing.T) {
	chk := require.New(t)
	outer := streampool.NewFlowTag()
	inner := streampool.NewFlowTag()

	errBody := errors.New("body-err")
	errOuter := errors.New("outer-err")
	errInner := errors.New("inner-err")

	err := streampool.WithFlow(context.Background(), func(context.Context) error {
		return errBody
	},
		outer.FollowUpFn(func(context.Context) error { return errOuter }),
		inner.FollowUpFn(func(context.Context) error { return errInner }),
	)
	chk.ErrorIs(err, errBody)
	chk.ErrorIs(err, errOuter)
	chk.ErrorIs(err, errInner)
	// Order: body first, then follow-ups LIFO (inner before outer).
	msg := err.Error()
	chk.True(
		strings.Index(msg, "body-err") < strings.Index(msg, "inner-err") &&
			strings.Index(msg, "inner-err") < strings.Index(msg, "outer-err"),
		"order must be body, inner, outer: %q", msg)
}

// TestFollowUpErrorCrossesFunnel: a tag follow-up whose last carrier is a funnel's
// adopted tag-union ref fires from the flush; if it errors, the error must surface
// via the funnel wave's drain. Exercises the flush-defer ordering — the fire's
// wave keep-alive is taken while the funnel barrier still holds the wave open.
//
//nolint:contextcheck // some ctxs here are rooted at context.Background(), outside the pool, on purpose
func TestFollowUpErrorCrossesFunnel(t *testing.T) {
	chk := require.New(t)
	tag := streampool.NewFlowTag()
	errFollowUp := errors.New("followup-across-funnel")

	inPool(t, context.Background(), func(ctx context.Context) {
		wave := streampool.NewWave(ctx)
		aggregator := streampool.NewMultiFunnel(streampool.NewAccumulatorFactory(func() streampool.Accumulator[int] {
			return streampool.NewAccumulator(
				func(_ context.Context, _ int, err error) (streampool.FlushPlan, error) {
					return streampool.FlushPlan{}, err
				},
				func(context.Context) error { return nil },
			)
		})).In(wave)

		// Scope submits one item then returns; the tag rides the fan-in and the
		// follow-up's last carrier becomes the funnel's adopted union ref, released
		// at flush.
		chk.NoError(streampool.WithFlow(context.Background(), func(ctx context.Context) error {
			return aggregator.Submit(ctx, 1)
		}, tag.FollowUpFn(func(context.Context) error { return errFollowUp })))

		err := wave.Drain(ctx)
		chk.ErrorIs(err, errFollowUp,
			"an erroring tag follow-up fired from the flush must surface via the wave drain")
	})
}

// TestFollowUpBundleValue: a follow-up under a value-bearing key receives the
// bundle ambiently — the fn ctx reads the key's value — regardless of option
// order within the call.
func TestFollowUpBundleValue(t *testing.T) {
	chk := require.New(t)
	txn := streampool.NewFlowKey[string]()

	var got atomic.Value
	err := streampool.WithFlow(context.Background(), func(ctx context.Context) error {
		return nil
	},
		// The value is bound and delivered as the handler argument in one call —
		// no ambient lookup, no order dependence.
		txn.FollowUpFn("tx-7", func(ctx context.Context, v string) error {
			got.Store([2]any{v, true})
			return nil
		}),
	)
	chk.NoError(err)
	chk.Equal([2]any{"tx-7", true}, got.Load())
}

// TestFollowUpConcurrentStress: many concurrent scopes, each with a follow-up
// and a burst of work items, hammering ref/unref and the firing state machine.
// Every follow-up must fire at least once, and the per-scope firing loop must
// resolve (run under -race in the suite).
func TestFollowUpConcurrentStress(t *testing.T) {
	if testing.Short() {
		t.Skip("stress test; skipped in -short")
	}
	chk := require.New(t)
	const scopes = 32
	const items = 16

	var fired atomic.Int32
	errs := make(chan error, scopes)
	for s := 0; s < scopes; s++ {
		go func() {
			tag := streampool.NewFlowTag()
			task := streampool.NewTaskLauncher(func(ctx context.Context) error { return nil })
			errs <- streampool.WithPool(context.Background(), func(ctx context.Context) error {
				wave := streampool.NewWave(ctx)
				return streampool.WithFlow(ctx, func(ctx context.Context) error {
					for i := 0; i < items; i++ {
						if err := task.In(wave).Start(ctx); err != nil {
							return err
						}
					}
					return wave.Drain(ctx)
				}, tag.FollowUpFn(func(context.Context) error { fired.Add(1); return nil }))
			})
		}()
	}
	for s := 0; s < scopes; s++ {
		chk.NoError(<-errs)
	}
	chk.Eventually(func() bool { return fired.Load() == scopes },
		5*time.Second, 5*time.Millisecond)
}

// ─── CP-F3: fan-in transfer/union ────────────────────────────────────────────

// TestFlowTagCrossesFunnel: a tag's presence and follow-up lifetime union
// through the accumulate→flush fan-in, on both flush drives. The follow-up
// must not fire while the aggregate is pending (the funnel's collected ref
// covers the gap after the accumulate items complete), the flush body must
// read the tag as present while the key's value stays severed, and work the
// flush dispatches downstream keeps the flow alive until IT completes.
//
//nolint:contextcheck // some ctxs here are rooted at context.Background(), outside the pool, on purpose
func TestFlowTagCrossesFunnel(t *testing.T) {
	for _, tc := range []struct {
		name string
		plan streampool.FlushPlan
	}{
		{"drain sweep flush", streampool.FlushAtClose()},
		{"inline past-deadline flush", streampool.FlushAt(time.Now())},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chk := require.New(t)
			checkout := streampool.NewFlowTag()
			reqCtx := streampool.NewFlowKey[string]()

			var fires atomic.Int32
			var flushSawTag, flushSawVal, downSawTag atomic.Bool
			var firedBeforeFlush atomic.Bool
			downRelease := make(chan struct{})
			fired := make(chan struct{})

			downstream := streampool.NewTaskLauncher(func(ctx context.Context) error {
				downSawTag.Store(checkout.InFlow(ctx))
				<-downRelease
				return nil
			})

			inPool(t, context.Background(), func(ctx context.Context) {
				wave := streampool.NewWave(ctx)
				aggregator := streampool.NewMultiFunnel(streampool.NewAccumulatorFactory(func() streampool.Accumulator[int] {
					return streampool.NewAccumulator(
						func(ctx context.Context, _ int, err error) (streampool.FlushPlan, error) {
							if err != nil {
								return streampool.FlushPlan{}, err
							}
							return tc.plan, nil
						},
						func(ctx context.Context) error {
							firedBeforeFlush.Store(fires.Load() > 0)
							flushSawTag.Store(checkout.InFlow(ctx))
							_, ok := reqCtx.From(ctx)
							flushSawVal.Store(ok)
							return downstream.Submit(ctx, struct{}{}) // ambient: same wave, tagged
						},
					)
				})).In(wave)

				err := streampool.WithFlow(context.Background(), func(ctx context.Context) error {
					for i := 0; i < 3; i++ {
						if err := aggregator.Submit(ctx, i); err != nil {
							return err
						}
					}
					return nil
				}, checkout.FollowUpFn(func(context.Context) error { fires.Add(1); close(fired); return nil }),
					reqCtx.Value("req-77"))
				chk.NoError(err)

				// Scope exited; accumulate items complete as they run; the funnel's
				// collected ref must keep the tag alive while the aggregate pends.
				go func() {
					time.Sleep(20 * time.Millisecond)
					close(downRelease)
				}()
				chk.NoError(wave.Drain(ctx))
			})

			select {
			case <-fired:
			case <-time.After(5 * time.Second):
				t.Fatal("follow-up never fired after flush + downstream completion")
			}
			chk.False(firedBeforeFlush.Load(), "fired before the flush ran — the fan-in transfer leaked the lifetime")
			chk.True(flushSawTag.Load(), "tag presence must cross the fan-in")
			chk.False(flushSawVal.Load(), "a value of the items does not cross the fan-in")
			chk.True(downSawTag.Load(), "flush-dispatched work inherits the tag")
			chk.EqualValues(1, fires.Load())
		})
	}
}

// TestFlowTagFunnelUnion: items from two independent scopes (two tags) that
// fold into one funnel instance reach its flush together, and both follow-ups
// fire after it — the union, not last-writer-wins. Whether the two items fold
// into one instance is up to timing (a second instance is made while the
// first item's accumulation is still running), so the scenario repeats until
// it has run with a single flush; every run checks that each tag reaches a
// flush and each follow-up fires once.
func TestFlowTagFunnelUnion(t *testing.T) {
	const maxAttempts = 50
	for attempt := range maxAttempts {
		if flowTagFunnelUnionOnce(t) {
			return
		}
		t.Logf("attempt %d: the items took separate instances; repeating", attempt+1)
	}
	t.Fatalf("no run of %d folded both items into one instance", maxAttempts)
}

// flowTagFunnelUnionOnce runs the scenario once and reports whether a single
// flush carried both items.
//
//nolint:contextcheck // some ctxs here are rooted at context.Background(), outside the pool, on purpose
func flowTagFunnelUnionOnce(t *testing.T) bool {
	t.Helper()
	chk := require.New(t)
	tagA := streampool.NewFlowTag()
	tagB := streampool.NewFlowTag()

	var firedA, firedB, flushes atomic.Int32
	var flushSawA, flushSawB, flushSawBoth atomic.Bool

	inPool(t, context.Background(), func(ctx context.Context) {
		wave := streampool.NewWave(ctx)
		aggregator := streampool.NewMultiFunnel(streampool.NewAccumulatorFactory(func() streampool.Accumulator[int] {
			return streampool.NewAccumulator(
				func(ctx context.Context, _ int, err error) (streampool.FlushPlan, error) {
					return streampool.FlushPlan{}, err
				},
				func(ctx context.Context) error {
					flushes.Add(1)
					a, b := tagA.InFlow(ctx), tagB.InFlow(ctx)
					if a {
						flushSawA.Store(true)
					}
					if b {
						flushSawB.Store(true)
					}
					if a && b {
						flushSawBoth.Store(true)
					}
					return nil
				},
			)
		})).In(wave)

		chk.NoError(streampool.WithFlow(context.Background(), func(ctx context.Context) error {
			return aggregator.Submit(ctx, 1)
		}, tagA.FollowUpFn(func(context.Context) error { firedA.Add(1); return nil })))
		chk.NoError(streampool.WithFlow(context.Background(), func(ctx context.Context) error {
			return aggregator.Submit(ctx, 2)
		}, tagB.FollowUpFn(func(context.Context) error { firedB.Add(1); return nil })))

		chk.NoError(wave.Drain(ctx))
	})
	chk.Eventually(func() bool { return firedA.Load() == 1 && firedB.Load() == 1 },
		5*time.Second, 2*time.Millisecond)
	chk.True(flushSawA.Load(), "scope A's tag reaches a flush")
	chk.True(flushSawB.Load(), "scope B's tag reaches a flush")
	if flushes.Load() == 1 {
		chk.True(flushSawBoth.Load(), "a single flush carries the union of both scopes' tags")
		return true
	}
	return false
}

// TestFlowFanInCascadeCover: a cascaded outer fire's chain can hold an instance
// that does not enclose the outer. Three Submits reach one funnel instance in
// this order: Submit(0) under tagD, Submit(1) under tagF, Submit(2) under tagG
// nested in tagF. The funnel's tag union is then [G, F, D]. G's fire runs with
// the chain [F, D]; its holds release F, whose fire chain is [D]. F's holds
// cover only F's enclosing instances, so the fire chain's own instances must
// stay covered until F's chain takes its references. Each follow-up must fire
// exactly once.
func TestFlowFanInCascadeCover(t *testing.T) {
	const maxAttempts = 50
	for attempt := range maxAttempts {
		if flowFanInCascadeCoverOnce(t) {
			return
		}
		t.Logf("attempt %d: the items took more than one instance; repeating", attempt+1)
	}
	t.Fatalf("no run of %d folded all items into one instance", maxAttempts)
}

//nolint:contextcheck // some ctxs here are rooted at context.Background(), outside the pool, on purpose
func flowFanInCascadeCoverOnce(t *testing.T) bool {
	t.Helper()
	chk := require.New(t)
	tagD := streampool.NewFlowTag()
	tagF := streampool.NewFlowTag()
	tagG := streampool.NewFlowTag()

	var firedD, firedF, firedG, accumulated, flushes atomic.Int32

	inPool(t, context.Background(), func(ctx context.Context) {
		wave := streampool.NewWave(ctx)
		aggregator := streampool.NewMultiFunnel(streampool.NewAccumulatorFactory(func() streampool.Accumulator[int] {
			return streampool.NewAccumulator(
				func(context.Context, int, error) (streampool.FlushPlan, error) {
					accumulated.Add(1)
					return streampool.FlushAtClose(), nil
				},
				func(context.Context) error {
					flushes.Add(1)
					return nil
				},
			)
		})).In(wave)
		submit := func(ctx context.Context, v int) error {
			want := accumulated.Load() + 1
			if err := aggregator.Submit(ctx, v); err != nil {
				return err
			}
			// Keep the accumulate order: the union order depends on it.
			chk.Eventually(func() bool { return accumulated.Load() >= want },
				5*time.Second, time.Millisecond)
			return nil
		}

		chk.NoError(streampool.WithFlow(context.Background(), func(ctx context.Context) error {
			return submit(ctx, 0)
		}, tagD.FollowUpFn(func(context.Context) error { firedD.Add(1); return nil })))

		chk.NoError(streampool.WithFlow(context.Background(), func(ctx context.Context) error {
			if err := submit(ctx, 1); err != nil {
				return err
			}
			return streampool.WithFlow(ctx, func(ctx context.Context) error {
				return submit(ctx, 2)
			}, tagG.FollowUpFn(func(context.Context) error { firedG.Add(1); return nil }))
		}, tagF.FollowUpFn(func(context.Context) error { firedF.Add(1); return nil })))

		chk.NoError(wave.Drain(ctx))
	})
	chk.Eventually(func() bool {
		return firedD.Load() >= 1 && firedF.Load() >= 1 && firedG.Load() >= 1
	}, 5*time.Second, time.Millisecond)
	time.Sleep(50 * time.Millisecond) // let a second fire show itself
	chk.Equal(int32(1), firedG.Load(), "G fired once")
	chk.Equal(int32(1), firedF.Load(), "F fired once")
	chk.Equal(int32(1), firedD.Load(), "D fired once")
	return flushes.Load() == 1
}

// ─── CP-F4: suppression, fresh roots, allocation guards ─────────────────────

// TestFlowSuppress: a suppressed key reads absent inside the scope (and in
// work dispatched there) while the outer scope is unaffected; a suppressed
// tag's follow-up reaches its nominal end without waiting for work in the
// suppressed subtree.
//
//nolint:contextcheck // some ctxs here are rooted at context.Background(), outside the pool, on purpose
func TestFlowSuppress(t *testing.T) {
	chk := require.New(t)
	key := streampool.NewFlowKey[string]()
	tag := streampool.NewFlowTag()

	release := make(chan struct{})
	fired := make(chan struct{})
	var suppressedBodySaw atomic.Value

	blocked := streampool.NewTaskLauncher(func(ctx context.Context) error {
		_, keyOK := key.From(ctx)
		suppressedBodySaw.Store([2]bool{keyOK, tag.InFlow(ctx)})
		<-release
		return nil
	})

	inPool(t, context.Background(), func(ctx context.Context) {
		wave := streampool.NewWave(ctx)
		err := streampool.WithFlow(context.Background(), func(outerCtx context.Context) error {
			return streampool.WithFlow(outerCtx, func(inCtx context.Context) error {
				_, ok := key.From(inCtx)
				chk.False(ok, "suppressed key reads absent in the scope")
				chk.False(tag.InFlow(inCtx), "suppressed tag reads absent in the scope")
				// Long-running work under the suppressed scope takes no refs.
				return blocked.In(wave).Start(inCtx)
			}, key.Suppress(), tag.Suppress())
		}, key.Value("outer"), tag.FollowUpFn(func(context.Context) error { close(fired); return nil }))
		chk.NoError(err)

		// The tag's only carriers were the scope and unsuppressed items (none):
		// it must fire even though the suppressed-subtree body still runs (or has
		// not even started — its refs were never taken, which is the point).
		select {
		case <-fired:
		case <-time.After(5 * time.Second):
			t.Fatal("suppressed subtree delayed the follow-up's nominal end")
		}
		close(release)
		chk.NoError(wave.Drain(ctx))
	})
	chk.Equal([2]bool{false, false}, suppressedBodySaw.Load(),
		"suppressed identities read absent in the subtree body")
}

// TestFlowDisconnectRoot: options apply left to right, one nested layer each
// (an option list is sugar for nested scopes). Disconnect drops the working
// set — the inherited chain AND earlier-listed siblings — so listed first it
// roots a fresh set that later siblings furnish; listed after a Value it
// drops that value too.
func TestFlowDisconnectRoot(t *testing.T) {
	chk := require.New(t)
	inherited := streampool.NewFlowKey[string]()
	freshKey := streampool.NewFlowKey[int]()

	err := streampool.WithFlow(context.Background(), func(outerCtx context.Context) error {
		// Disconnect FIRST: fresh root; later siblings add to it.
		if err := streampool.WithFlow(outerCtx, func(inCtx context.Context) error {
			_, ok := inherited.From(inCtx)
			chk.False(ok, "fresh root inherits nothing")
			v, ok := freshKey.From(inCtx)
			chk.True(ok)
			chk.Equal(9, v)
			return nil
		}, streampool.Disconnect(), freshKey.Value(9)); err != nil {
			return err
		}
		// Disconnect AFTER a Value: the earlier layer is dropped with the
		// working set.
		return streampool.WithFlow(outerCtx, func(inCtx context.Context) error {
			_, ok := inherited.From(inCtx)
			chk.False(ok, "inherited set dropped")
			_, ok = freshKey.From(inCtx)
			chk.False(ok, "a Value listed before Disconnect is dropped too")
			return nil
		}, freshKey.Value(9), streampool.Disconnect())
	}, inherited.Value("outer"))
	chk.NoError(err)
}

// TestFlowOptionOrder pins the left-to-right layering rule beyond Disconnect:
// a later Value shadows an earlier sibling (inner layer wins), Suppress acts
// on the chain as built so far (it can suppress an earlier sibling, and a
// later re-add lands after it), and a follow-up listed before Disconnect
// still registers — it gains no carriers from the body and fires at scope
// exit as an empty flow.
func TestFlowOptionOrder(t *testing.T) {
	chk := require.New(t)
	key := streampool.NewFlowKey[int]()
	tag := streampool.NewFlowTag()

	// Later sibling shadows earlier.
	chk.NoError(streampool.WithFlow(context.Background(), func(ctx context.Context) error {
		v, ok := key.From(ctx)
		chk.True(ok)
		chk.Equal(2, v, "the later Value is the inner layer and wins")
		return nil
	}, key.Value(1), key.Value(2)))

	// Suppress acts on the working chain: it removes an earlier sibling…
	chk.NoError(streampool.WithFlow(context.Background(), func(ctx context.Context) error {
		chk.False(tag.InFlow(ctx), "Suppress removes the earlier sibling Infuse")
		return nil
	}, tag.Infuse(), tag.Suppress()))
	// …and a later re-add lands after it.
	chk.NoError(streampool.WithFlow(context.Background(), func(ctx context.Context) error {
		chk.True(tag.InFlow(ctx), "an Infuse after Suppress re-establishes presence")
		return nil
	}, tag.Suppress(), tag.Infuse()))

	// A follow-up listed before Disconnect registers in the outer layer: the
	// body runs disconnected from it, and it fires at scope exit, empty.
	var fired atomic.Bool
	var bodySawKey atomic.Bool
	chk.NoError(streampool.WithFlow(context.Background(), func(ctx context.Context) error {
		_, ok := key.From(ctx)
		bodySawKey.Store(ok)
		return nil
	}, key.FollowUpFn(7, func(context.Context, int) error {
		fired.Store(true)
		return nil
	}), streampool.Disconnect()))
	chk.False(bodySawKey.Load(), "the body runs under the post-Disconnect layer")
	chk.True(fired.Load(), "a pre-Disconnect follow-up still fires, at scope exit")
}

// TestFlowAllocFloors guards the flow cost model: the degenerate WithFlow is
// free; a value-registering scope pays a small constant (scope meta + rider
// snapshot + ctxpool child on first use — never per dispatch); reads are
// free. Floors use the allocsPerOp minimum like the other alloc guards.
func TestFlowAllocFloors(t *testing.T) {
	if raceEnabled {
		// Alloc floors are documented no-race runs: the race runtime adds its
		// own allocations, tripping the hard 0-floors spuriously.
		t.Skip("alloc floors are measured without the race detector")
	}
	key := streampool.NewFlowKey[int]()
	body := func(context.Context) error { return nil }
	ctx := context.Background()

	degenerate := allocsPerOp(t, 100, 1000, func() {
		_ = streampool.WithFlow(ctx, body)
	})
	if degenerate != 0 {
		t.Errorf("zero-opt WithFlow allocates %v/op; must be 0", degenerate)
	}

	opt := key.Value(7) // reused option value: measures the scope, not boxing
	scope := allocsPerOp(t, 100, 1000, func() {
		_ = streampool.WithFlow(ctx, body, opt)
	})
	// The scope meta, its ctxpool child, and the refcounted rider node are all
	// pooled (docs/decisions/flow-rider-chain.md), so a value-registering scope
	// allocates nothing warm. A hard floor, like the degenerate case.
	const scopeCeiling = 0
	if scope > scopeCeiling {
		t.Errorf("value-registering WithFlow allocates %v/op; ceiling %d", scope, scopeCeiling)
	}

	// Read inside the scope: the scope ctx and its meta are pooled and freed at
	// WithFlow return (retain-of-a-scope-ctx is undefined), so From must be
	// measured while the scope is live.
	var reads float64
	_ = streampool.WithFlow(ctx, func(c context.Context) error {
		reads = allocsPerOp(t, 100, 1000, func() {
			_, _ = key.From(c)
		})
		return nil
	}, key.Value(7))
	if reads != 0 {
		t.Errorf("key.From allocates %v/op; must be 0", reads)
	}
}

// TestFlowScopeWithLimiter: a limiter-bound dispatch from inside a top-level
// WithFlow scope — the wave-less scope meta must be transparent to the permit
// cache-ancestry walk (regression: ensureCache/ensureCacheChain panicked on a
// nil wave).
//
//nolint:contextcheck // some ctxs here are rooted at context.Background(), outside the pool, on purpose
func TestFlowScopeWithLimiter(t *testing.T) {
	chk := require.New(t)
	key := streampool.NewFlowKey[int]()
	sem := streampool.NewSemaphore(2)

	var saw atomic.Value
	task := streampool.NewTaskLauncher(func(ctx context.Context) error {
		v, ok := key.From(ctx)
		saw.Store([2]any{v, ok})
		return nil
	}).WithLimits(sem)

	inPool(t, context.Background(), func(ctx context.Context) {
		wave := streampool.NewWave(ctx)
		err := streampool.WithFlow(context.Background(), func(ctx context.Context) error {
			return task.In(wave).Start(ctx)
		}, key.Value(3))
		chk.NoError(err)
		chk.NoError(wave.Drain(ctx))
	})
	chk.Equal([2]any{3, true}, saw.Load())
}

// ─── CP-R4: anonymous follow-up + bare presence ──────────────────────────────

// TestFlowFollowUpAnonymous: FlowFollowUp fires exactly once at the flow's true
// end and, being DAG-scoped, crosses a funnel fan-in — like a tag follow-up but
// with no name to query or suppress.
//
//nolint:contextcheck // some ctxs here are rooted at context.Background(), outside the pool, on purpose
func TestFlowFollowUpAnonymous(t *testing.T) {
	chk := require.New(t)

	// Fires once at scope exit for a synchronous scope.
	var fired atomic.Int32
	chk.NoError(streampool.WithFlow(context.Background(), func(context.Context) error { return nil },
		streampool.FlowFollowUp(streampool.FlowTagFollowUpFunc(func(context.Context) error {
			fired.Add(1)
			return nil
		}))))
	chk.EqualValues(1, fired.Load())

	// Two anonymous registrations in one scope are independent (distinct minted
	// identities), so both fire.
	var a, b atomic.Int32
	chk.NoError(streampool.WithFlow(context.Background(), func(context.Context) error { return nil },
		streampool.FlowFollowUpFn(func(context.Context) error { a.Add(1); return nil }),
		streampool.FlowFollowUpFn(func(context.Context) error { b.Add(1); return nil })))
	chk.EqualValues(1, a.Load())
	chk.EqualValues(1, b.Load())

	// Crosses a funnel: the anonymous follow-up must not fire before the flush,
	// and fires once after the aggregate completes.
	var xfired atomic.Int32
	var firedBeforeFlush atomic.Bool
	inPool(t, context.Background(), func(ctx context.Context) {
		wave := streampool.NewWave(ctx)
		aggregator := streampool.NewMultiFunnel(streampool.NewAccumulatorFactory(func() streampool.Accumulator[int] {
			return streampool.NewAccumulator(
				func(context.Context, int, error) (streampool.FlushPlan, error) { return streampool.FlushAtClose(), nil },
				func(context.Context) error { firedBeforeFlush.Store(xfired.Load() > 0); return nil },
			)
		})).In(wave)
		err := streampool.WithFlow(context.Background(), func(ctx context.Context) error {
			for i := 0; i < 3; i++ {
				if err := aggregator.Submit(ctx, i); err != nil {
					return err
				}
			}
			return nil
		}, streampool.FlowFollowUpFn(func(context.Context) error { xfired.Add(1); return nil }))
		chk.NoError(err)
		chk.NoError(wave.Drain(ctx))
	})
	chk.Eventually(func() bool { return xfired.Load() == 1 }, 5*time.Second, 5*time.Millisecond)
	chk.False(firedBeforeFlush.Load(), "anonymous follow-up crossed the funnel — must not fire before flush")
}

// TestFlowTagInfuse: bare presence — InFlow reports the tag with no follow-up
// lifetime, presence crosses a funnel (ORs through), and Suppress clears it.
//
//nolint:contextcheck // some ctxs here are rooted at context.Background(), outside the pool, on purpose
func TestFlowTagInfuse(t *testing.T) {
	chk := require.New(t)
	tag := streampool.NewFlowTag()

	// Present inside, absent outside; no follow-up means nothing to fire.
	var inScope, downstream atomic.Bool
	chk.False(tag.InFlow(context.Background()))

	inPool(t, context.Background(), func(ctx context.Context) {
		wave := streampool.NewWave(ctx)
		downTask := streampool.NewTaskLauncher(func(ctx context.Context) error {
			downstream.Store(tag.InFlow(ctx))
			return nil
		})
		aggregator := streampool.NewMultiFunnel(streampool.NewAccumulatorFactory(func() streampool.Accumulator[int] {
			return streampool.NewAccumulator(
				func(context.Context, int, error) (streampool.FlushPlan, error) { return streampool.FlushAtClose(), nil },
				func(ctx context.Context) error {
					chk.True(tag.InFlow(ctx), "infused presence crosses the fan-in to the flush")
					return downTask.Submit(ctx, struct{}{})
				},
			)
		})).In(wave)
		err := streampool.WithFlow(context.Background(), func(ctx context.Context) error {
			inScope.Store(tag.InFlow(ctx))
			return aggregator.Submit(ctx, 1)
		}, tag.Infuse())
		chk.NoError(err)
		chk.NoError(wave.Drain(ctx))
	})
	chk.True(inScope.Load(), "Infuse marks presence in the scope")
	chk.True(downstream.Load(), "presence ORs through the fan-in to downstream work")

	// Suppress clears an infused presence in a nested scope.
	var sup atomic.Bool
	chk.NoError(streampool.WithFlow(context.Background(), func(ctx context.Context) error {
		return streampool.WithFlow(ctx, func(c context.Context) error {
			sup.Store(tag.InFlow(c))
			return nil
		}, tag.Suppress())
	}, tag.Infuse()))
	chk.False(sup.Load(), "Suppress clears the infused presence in the subtree")
}

// ─── CP-F7: skim handlers as flow continuations ──────────────────────────────

// TestFlowSkimContinuation: a skim result is a CONTINUATION, not a fan-in — the
// handler runs under the PRODUCING ITEM's riders (item-over-driver shadowing),
// and a follow-up on the item's flow must not fire while the result awaits
// skimming.
func TestFlowSkimContinuation(t *testing.T) {
	chk := require.New(t)
	driverKey := streampool.NewFlowKey[string]()
	itemKey := streampool.NewFlowKey[string]()
	itemTag := streampool.NewFlowTag()

	var skimSawDriver, skimSawItem atomic.Value
	var skimRan, followUpSawSkim atomic.Bool
	inPool(t, context.Background(), func(ctx context.Context) {
		wave := streampool.NewWave(ctx)

		collector := streampool.NewSkimmer(streampool.HandlerFunc[int](
			func(ctx context.Context, _ int, err error) error {
				if err != nil {
					return err
				}
				dv, dok := driverKey.From(ctx)
				iv, iok := itemKey.From(ctx)
				skimSawDriver.Store([2]any{dv, dok})
				skimSawItem.Store([2]any{iv, iok})
				// The item's own tag is peeled inside its handler? No — the tag rides the
				// continuation and is present (it is not the follow-up's own body here).
				chk.True(itemTag.InFlow(ctx), "item's tag present in the skim continuation")
				skimRan.Store(true)
				return nil
			},
		))

		// A launcher whose body opens a per-item scope and submits a skim result under
		// it, plus a follow-up on the item's flow.
		producer := streampool.NewFnLauncher(func(ctx context.Context, _ int, err error) error {
			if err != nil {
				return err
			}
			return streampool.WithFlow(ctx, func(ctx context.Context) error {
				return collector.Submit(ctx, 1)
			}, itemKey.Value("item-x"),
				itemTag.FollowUpFn(func(context.Context) error {
					followUpSawSkim.Store(skimRan.Load())
					return nil
				}))
		})

		err := streampool.WithFlow(ctx, func(ctx context.Context) error {
			if err := producer.In(wave).Submit(ctx, 0); err != nil {
				return err
			}
			return wave.Drain(ctx)
		}, driverKey.Value("driver"))
		chk.NoError(err)
	})

	chk.Equal([2]any{"driver", true}, skimSawDriver.Load(), "skim continuation inherits the driver value")
	chk.Equal([2]any{"item-x", true}, skimSawItem.Load(), "CP-F7: skim continuation carries the producing item's value")
	chk.Eventually(followUpSawSkim.Load, 5*time.Second, 5*time.Millisecond,
		"item follow-up must fire only after its result was skimmed")
}

// TestFlowSkimRiderFreeItemIsolation: within one skim drive, a RIDER-FREE item
// processed after a rider-carrying one must not see the previous item's flow
// values — it runs under the drive's own riders (docs/decisions/
// driver-contexts.md, "Skim handlers get a per-item child context"). The
// rider-carrying→rider-free order is structural here: the
// rider-carrying item's own handler submits the rider-free item, so it is
// necessarily handled later in the same drive.
//
//nolint:contextcheck // some ctxs here are rooted at context.Background(), outside the pool, on purpose
func TestFlowSkimRiderFreeItemIsolation(t *testing.T) {
	chk := require.New(t)
	driverKey := streampool.NewFlowKey[string]()
	itemKey := streampool.NewFlowKey[string]()

	type seen struct {
		value     int
		itemVal   string
		itemOK    bool
		driverVal string
		driverOK  bool
	}
	var mu sync.Mutex
	var handled []seen

	inPool(t, context.Background(), func(ctx context.Context) {
		wave := streampool.NewWave(ctx)

		var collector streampool.Skimmer[int]
		collector = streampool.NewSkimmer(streampool.HandlerFunc[int](
			func(ctx context.Context, v int, err error) error {
				if err != nil {
					return err
				}
				iv, iok := itemKey.From(ctx)
				dv, dok := driverKey.From(ctx)
				mu.Lock()
				handled = append(handled, seen{v, iv, iok, dv, dok})
				mu.Unlock()
				if v == 1 {
					// The rider-free item, submitted from a bare ctx (NO riders
					// captured) while the rider-carrying item is being handled — so
					// it is skimmed after this one, in this same drive.
					//nolint:contextcheck // deliberately rider-free: a bare-ctx submit is the regression case
					return collector.In(wave).Submit(context.Background(), 2)
				}
				return nil
			},
		))

		// The producer body posts the rider-carrying item from a per-item scope.
		producer := streampool.NewFnLauncher(func(ctx context.Context, _ int, err error) error {
			if err != nil {
				return err
			}
			return streampool.WithFlow(ctx, func(ctx context.Context) error {
				return collector.Submit(ctx, 1)
			}, itemKey.Value("carry-x"))
		})

		// Dispatch outside any flow scope: the producer's body ctx is rider-free.
		chk.NoError(producer.In(wave).Submit(ctx, 0))

		// Drive under a scope of its own: the rider-free item must inherit THESE
		// riders — not the previous item's. The drive skims while the wave is
		// still open, since the handler's bare-ctx submit is a top-level add,
		// which a closed wave refuses.
		err := streampool.WithFlow(ctx, func(ctx context.Context) error {
			deadline := time.Now().Add(5 * time.Second)
			for {
				if err := streampool.TrySkimAll(ctx); err != nil {
					return err
				}
				mu.Lock()
				n := len(handled)
				mu.Unlock()
				if n == 2 {
					return wave.Drain(ctx)
				}
				if time.Now().After(deadline) {
					return errors.New("the two items were not handled in time")
				}
				time.Sleep(time.Millisecond)
			}
		}, driverKey.Value("driver"))
		chk.NoError(err)
	})

	chk.Equal([]seen{
		{1, "carry-x", true, "", false},
		{2, "", false, "driver", true},
	}, handled)
}

// ─── CP-R6a: definitional tag follow-up (shared-chain) ───────────────────────

// TestFlowDefinitionalFollowUp: a follow-up bound to a tag's identity at
// declaration fires ONCE per flow carrying the tag — idempotent across repeated
// infusion in a shared chain, and once across a funnel fan-in. (Coalescing of
// INDEPENDENT flows converging is CP-R6b.)
func TestFlowDefinitionalFollowUp(t *testing.T) {
	chk := require.New(t)
	var fires atomic.Int32
	audit := streampool.NewFlowTag(
		streampool.FlowFollowUpFn(func(context.Context) error { fires.Add(1); return nil }))

	// Single infusion → one fire; InFlow reports presence.
	chk.NoError(streampool.WithFlow(context.Background(), func(ctx context.Context) error {
		chk.True(audit.InFlow(ctx), "infused definitional tag reads present")
		return nil
	}, audit.Infuse()))
	chk.EqualValues(1, fires.Load())

	// Repeated (nested) infusion in one flow → still one fire.
	fires.Store(0)
	chk.NoError(streampool.WithFlow(context.Background(), func(ctx context.Context) error {
		return streampool.WithFlow(ctx, func(ctx context.Context) error {
			return streampool.WithFlow(ctx, func(context.Context) error { return nil }, audit.Infuse())
		}, audit.Infuse())
	}, audit.Infuse()))
	chk.EqualValues(1, fires.Load(), "fires once per flow despite N infusions")

	// Across a funnel fan-in → one fire after the aggregate completes.
	fires.Store(0)
	var firedBeforeFlush atomic.Bool
	inPool(t, context.Background(), func(ctx context.Context) {
		wave := streampool.NewWave(ctx)
		agg := streampool.NewMultiFunnel(streampool.NewAccumulatorFactory(func() streampool.Accumulator[int] {
			return streampool.NewAccumulator(
				func(context.Context, int, error) (streampool.FlushPlan, error) { return streampool.FlushAtClose(), nil },
				func(context.Context) error { return nil })
		})).In(wave)
		chk.NoError(streampool.WithFlow(ctx, func(ctx context.Context) error {
			for i := 0; i < 3; i++ {
				if err := agg.Submit(ctx, i); err != nil {
					return err
				}
			}
			firedBeforeFlush.Store(fires.Load() > 0)
			return wave.Drain(ctx)
		}, audit.Infuse()))
	})
	chk.Eventually(func() bool { return fires.Load() == 1 }, 5*time.Second, 5*time.Millisecond,
		"definitional follow-up fires once across the funnel")
	chk.False(firedBeforeFlush.Load(), "must not fire before the aggregate completes")
}

// TestFlowDefinitionalCoalesce: two INDEPENDENT flows (no common ancestor) that
// converge into the SAME funnel instance coalesce so the definitional follow-up
// fires ONCE for that aggregate, not once per input flow (CP-R6b). A funnel
// instance IS one aggregated flow — a flow is defined by its data, not its
// operations — so whether two independent submits land in one instance is a runtime
// accident (submit runs inline or async). This test therefore requires only that
// coalescing is OBSERVED across iterations and the count is always in the valid
// [1,2] range (never zero — a hang — never over-firing); the deterministic
// single-fire proof is the white-box TestFlowCoalesceMechanism.
//
//nolint:contextcheck // some ctxs here are rooted at context.Background(), outside the pool, on purpose
func TestFlowDefinitionalCoalesce(t *testing.T) {
	chk := require.New(t)
	coalesced := 0
	for iter := 0; iter < 40; iter++ {
		var fires atomic.Int32
		audit := streampool.NewFlowTag(
			streampool.FlowFollowUpFn(func(context.Context) error { fires.Add(1); return nil }))
		inPool(t, context.Background(), func(ctx context.Context) {
			wave := streampool.NewWave(ctx)
			agg := streampool.NewMultiFunnel(streampool.NewAccumulatorFactory(func() streampool.Accumulator[int] {
				return streampool.NewAccumulator(
					func(context.Context, int, error) (streampool.FlushPlan, error) { return streampool.FlushAtClose(), nil },
					func(context.Context) error { return nil })
			})).In(wave)
			// Two independent flow roots (each rooted at Background — no common ancestor),
			// each infusing the tag, both feeding one funnel.
			for i := 0; i < 2; i++ {
				v := i
				chk.NoError(streampool.WithFlow(context.Background(), func(ctx context.Context) error {
					return agg.Submit(ctx, v)
				}, audit.Infuse()))
			}
			chk.NoError(wave.Drain(ctx))
		})
		chk.Eventually(func() bool { return fires.Load() >= 1 }, 5*time.Second, 5*time.Millisecond,
			"the definitional follow-up fires (no hang)")
		chk.LessOrEqual(fires.Load(), int32(2), "never fires more than once per input flow")
		if fires.Load() == 1 {
			coalesced++
		}
	}
	chk.Positive(coalesced, "co-accumulated independent flows coalesce to a single fire")
}

// TestFlowDefinitionalTagPanics: NewFlowTag rejects a non-follow-up option.
func TestFlowDefinitionalTagPanics(t *testing.T) {
	chk := require.New(t)
	key := streampool.NewFlowKey[int]()
	chk.PanicsWithValue(
		"streampool: NewFlowTag accepts only a FlowFollowUp/FlowFollowUpFn option",
		func() { _ = streampool.NewFlowTag(key.Value(1)) })
}

// ─── driver-contexts step 3: fire = the last carrier's continuation ──────────

// TestFollowUpFiresAsCarrierContinuation: the fire runs under the LAST
// CARRIER's context — it sees riders the last carrier acquired AFTER the
// follow-up's registration (a nested WithFlow's value), with the fired
// binding itself peeled (no re-fire, no self-presence)
// (docs/decisions/driver-contexts.md, "Fire: the last carrier's continuation").
//
//nolint:contextcheck // some ctxs here are rooted at context.Background(), outside the pool, on purpose
func TestFollowUpFiresAsCarrierContinuation(t *testing.T) {
	chk := require.New(t)
	key := streampool.NewFlowKey[string]()
	tag := streampool.NewFlowTag()

	inPool(t, context.Background(), func(ctx context.Context) {
		wave := streampool.NewWave(ctx)
		var fireSawKey atomic.Value
		var fireSawTag, fired atomic.Bool

		release := make(chan struct{})
		task := streampool.NewTaskLauncher(func(ctx context.Context) error {
			<-release
			return nil
		})

		err := streampool.WithFlow(context.Background(), func(ctx context.Context) error {
			// The task is dispatched from a nested value scope INSIDE the tag's
			// flow: its rider chain is [key=post-reg] → [tag] → …, and it is the
			// flow's last carrier (the enclosing scope exits while it still runs).
			return streampool.WithFlow(ctx, func(ctx context.Context) error {
				return task.In(wave).Start(ctx)
			}, key.Value("post-reg"))
		}, tag.FollowUpFn(func(ctx context.Context) error {
			v, ok := key.From(ctx)
			fireSawKey.Store([2]any{v, ok})
			fireSawTag.Store(tag.InFlow(ctx))
			fired.Store(true)
			return nil
		}))
		chk.NoError(err)

		// The scope has exited (its carrier ref released); the task is the last
		// carrier. Its completion fires the follow-up as its continuation.
		close(release)
		chk.NoError(wave.Drain(ctx))

		chk.Eventually(fired.Load, 5*time.Second, 2*time.Millisecond, "follow-up fires after the last carrier")
		chk.Equal([2]any{"post-reg", true}, fireSawKey.Load(),
			"fire sees the rider the last carrier acquired after registration")
		chk.False(fireSawTag.Load(), "the fired binding is peeled from the fire's chain")
	})
}

// TestFollowUpFireShieldedFromCancellation pins the resolution of the design
// record's open point (docs/decisions/driver-contexts.md, "Fire"): a follow-up
// fire is end-of-flow work — it must run, with a usable (non-canceled) ctx,
// even when the last carrier's submit ctx was canceled long before the fire.
// The carrier's context contributes its RIDERS to the fire (the continuation
// semantics), never its cancellation.
//
//nolint:contextcheck // some ctxs here are rooted at context.Background(), outside the pool, on purpose
func TestFollowUpFireShieldedFromCancellation(t *testing.T) {
	chk := require.New(t)
	key := streampool.NewFlowKey[string]()
	tag := streampool.NewFlowTag()

	inPool(t, context.Background(), func(ctx context.Context) {
		wave := streampool.NewWave(ctx)
		var fireCtxErr atomic.Value
		var fireSawKey atomic.Value
		var fired atomic.Bool

		release := make(chan struct{})
		task := streampool.NewTaskLauncher(func(ctx context.Context) error {
			<-release
			return nil
		})

		cancelable, cancel := context.WithCancel(context.Background())
		err := streampool.WithFlow(cancelable, func(ctx context.Context) error {
			return streampool.WithFlow(ctx, func(ctx context.Context) error {
				return task.In(wave).Start(ctx)
			}, key.Value("v"))
		}, tag.FollowUpFn(func(ctx context.Context) error {
			fireCtxErr.Store([1]any{ctx.Err()})
			v, ok := key.From(ctx)
			fireSawKey.Store([2]any{v, ok})
			fired.Store(true)
			return nil
		}))
		chk.NoError(err)

		// The submitter's ctx dies while the task — the flow's last carrier — is
		// still running.
		cancel()
		close(release)
		chk.NoError(wave.Drain(ctx))

		chk.Eventually(fired.Load, 5*time.Second, 2*time.Millisecond, "fire runs despite the canceled submit ctx")
		chk.Equal([1]any{error(nil)}, fireCtxErr.Load(), "fire ctx is not canceled by the carrier's chain")
		chk.Equal([2]any{"v", true}, fireSawKey.Load(), "carrier riders still delivered")
	})
}
