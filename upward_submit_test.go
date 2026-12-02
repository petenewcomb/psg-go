// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool_test

// Experiment (PN 11-27): does a submit into an ANCESTOR wave still need to be
// rejected? Each test builds a parent wave P whose body drains a child wave C
// (parked in C's drain), and a C-side body that submits back into P.

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/petenewcomb/streampool"
	"github.com/stretchr/testify/require"
)

const innerLimited = "inner-limited"

func runUpward(t *testing.T, name string, fn func(ctx context.Context) error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				done <- panicErr{r}
			}
		}()
		done <- fn(ctx)
	}()
	select {
	case err := <-done:
		require.NoError(t, err, name)
	case <-time.After(15 * time.Second):
		t.Fatalf("%s: hang", name)
	}
}

type panicErr struct{ v any }

func (p panicErr) Error() string { return "panic: " + anyString(p.v) }

func anyString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return "non-string panic"
}

// parentChild runs: P outer task (limits outerLim) creates C, starts one C task
// (limits innerLim) running childBody, drains C, returns. Top level drains P.
func parentChild(
	ctx context.Context,
	outerLim, innerLim []streampool.Limiter,
	childBody func(ctx context.Context, p streampool.Wave) error,
) error {
	p := streampool.NewWave()
	outer := streampool.NewTaskLauncher(func(ctx context.Context) error {
		c := streampool.NewWave()
		inner := streampool.NewTaskLauncher(func(ctx context.Context) error {
			return childBody(ctx, p)
		}).WithLimits(innerLim...)
		if err := inner.In(c).Start(ctx); err != nil {
			return err
		}
		return c.CloseAndSkimAll(ctx)
	}).WithLimits(outerLim...)
	if err := outer.In(p).Start(ctx); err != nil {
		return err
	}
	return p.CloseAndSkimAll(ctx)
}

func TestUpwardSubmitUnlimited(t *testing.T) {
	var ran atomic.Int32
	runUpward(t, "unlimited", func(ctx context.Context) error {
		err := parentChild(ctx, nil, nil, func(ctx context.Context, p streampool.Wave) error {
			return streampool.NewTaskLauncher(func(context.Context) error {
				ran.Add(1)
				return nil
			}).In(p).Start(ctx)
		})
		if err == nil && ran.Load() != 1 {
			t.Errorf("upward task ran %d times", ran.Load())
		}
		return err
	})
}

func TestUpwardSubmitSharedSemaphore(t *testing.T) {
	for _, mode := range []string{"blocking", "try"} {
		t.Run(mode, func(t *testing.T) {
			var ran atomic.Int32
			runUpward(t, mode, func(ctx context.Context) error {
				lim := streampool.NewSemaphore(1)
				ls := []streampool.Limiter{lim}
				err := parentChild(ctx, ls, ls, func(ctx context.Context, p streampool.Wave) error {
					up := streampool.NewTaskLauncher(func(context.Context) error {
						ran.Add(1)
						return nil
					}).WithLimits(lim).In(p)
					if mode == "blocking" {
						return up.Start(ctx)
					}
					ok, err := up.TryStart(ctx, time.Now().Add(2*time.Second))
					if err == nil && !ok {
						ran.Add(1) // a Try miss is a legitimate outcome
					}
					return err
				})
				if err == nil && ran.Load() != 1 {
					t.Errorf("upward task ran %d times", ran.Load())
				}
				return err
			})
		})
	}
}

func TestUpwardSubmitToLimitedFunnelAndSkimmer(t *testing.T) {
	var sum, skimmed atomic.Int32
	runUpward(t, "funnel+skimmer", func(ctx context.Context) error {
		lim := streampool.NewSemaphore(1)
		ls := []streampool.Limiter{lim}
		p := streampool.NewWave()
		f := streampool.NewFnFunnel(p, func() streampool.Accumulator[int32] {
			var acc int32
			return streampool.NewAccumulator(
				func(_ context.Context, v int32, _ error) (time.Time, error) {
					acc += v
					return time.Time{}, nil
				},
				func(context.Context) error {
					sum.Add(acc)
					return nil
				},
			)
		}).WithLimits(lim).WithFlushLimits(lim)
		sk := streampool.NewFnSkimmer(func(_ context.Context, v int32, _ error) error {
			skimmed.Add(v)
			return nil
		}).In(p)
		outer := streampool.NewTaskLauncher(func(ctx context.Context) error {
			c := streampool.NewWave()
			inner := streampool.NewTaskLauncher(func(ctx context.Context) error {
				for i := int32(1); i <= 3; i++ {
					if err := f.Submit(ctx, i); err != nil {
						return err
					}
					if err := sk.Submit(ctx, i); err != nil {
						return err
					}
				}
				return nil
			}).WithLimits(ls...)
			if err := inner.In(c).Start(ctx); err != nil {
				return err
			}
			return c.CloseAndSkimAll(ctx)
		}).WithLimits(ls...)
		if err := outer.In(p).Start(ctx); err != nil {
			return err
		}
		err := p.CloseAndSkimAll(ctx)
		if err == nil && (sum.Load() != 6 || skimmed.Load() != 6) {
			t.Errorf("sum=%d skimmed=%d, want 6 and 6", sum.Load(), skimmed.Load())
		}
		return err
	})
}

func TestUpwardSubmitFromChildSkimHandler(t *testing.T) {
	var ran atomic.Int32
	runUpward(t, "skim handler", func(ctx context.Context) error {
		lim := streampool.NewSemaphore(1)
		p := streampool.NewWave()
		outer := streampool.NewTaskLauncher(func(ctx context.Context) error {
			c := streampool.NewWave()
			handler := streampool.NewFnSkimmer(func(ctx context.Context, _ bool, _ error) error {
				return streampool.NewTaskLauncher(func(context.Context) error {
					ran.Add(1)
					return nil
				}).WithLimits(lim).In(p).Start(ctx)
			}).In(c)
			inner := streampool.NewTaskLauncher(func(ctx context.Context) error {
				return handler.Submit(ctx, true)
			}).WithLimits(lim)
			if err := inner.In(c).Start(ctx); err != nil {
				return err
			}
			return c.CloseAndSkimAll(ctx)
		}).WithLimits(lim)
		if err := outer.In(p).Start(ctx); err != nil {
			return err
		}
		err := p.CloseAndSkimAll(ctx)
		if err == nil && ran.Load() != 1 {
			t.Errorf("upward task ran %d times", ran.Load())
		}
		return err
	})
}

func TestUpwardSubmitDepthTwo(t *testing.T) {
	var ran atomic.Int32
	runUpward(t, "depth 2", func(ctx context.Context) error {
		lim := streampool.NewSemaphore(1)
		ls := []streampool.Limiter{lim}
		err := parentChild(ctx, ls, ls, func(ctx context.Context, p streampool.Wave) error {
			g := streampool.NewWave()
			if err := streampool.NewTaskLauncher(func(ctx context.Context) error {
				return streampool.NewTaskLauncher(func(context.Context) error {
					ran.Add(1)
					return nil
				}).WithLimits(lim).In(p).Start(ctx)
			}).WithLimits(lim).In(g).Start(ctx); err != nil {
				return err
			}
			return g.CloseAndSkimAll(ctx)
		})
		if err == nil && ran.Load() != 1 {
			t.Errorf("upward task ran %d times", ran.Load())
		}
		return err
	})
}

// The parent's top-level drain is already running (it closed P) when the
// upward submit happens: the outer body waits for a signal the top level sends
// only after it has entered CloseAndSkimAll.
func TestUpwardSubmitAfterParentClose(t *testing.T) {
	var ran atomic.Int32
	runUpward(t, "late", func(ctx context.Context) error {
		p := streampool.NewWave()
		closing := make(chan struct{})
		outer := streampool.NewTaskLauncher(func(ctx context.Context) error {
			<-closing
			time.Sleep(20 * time.Millisecond) // let CloseAndSkimAll close P first
			c := streampool.NewWave()
			if err := streampool.NewTaskLauncher(func(ctx context.Context) error {
				return streampool.NewTaskLauncher(func(context.Context) error {
					ran.Add(1)
					return nil
				}).In(p).Start(ctx)
			}).In(c).Start(ctx); err != nil {
				return err
			}
			return c.CloseAndSkimAll(ctx)
		})
		if err := outer.In(p).Start(ctx); err != nil {
			return err
		}
		close(closing)
		err := p.CloseAndSkimAll(ctx)
		if err == nil && ran.Load() != 1 {
			t.Errorf("upward task ran %d times", ran.Load())
		}
		return err
	})
}

// concurrency tracker for one limiter's bodies
type concTrack struct{ cur, max atomic.Int32 }

func (c *concTrack) enter() {
	n := c.cur.Add(1)
	for {
		m := c.max.Load()
		if n <= m || c.max.CompareAndSwap(m, n) {
			return
		}
	}
}
func (c *concTrack) exit() { c.cur.Add(-1) }

// T (limit L=1) parks in C's drain; S (limit L) in C submits B (limit L) up
// into P. B outlives C's drain. Does B run concurrently with T after T's
// reclaim?
func TestUpwardSubmitOvershoot(t *testing.T) {
	for _, mode := range []string{innerLimited, "inner-unlimited"} {
		t.Run(mode, func(t *testing.T) {
			var tr concTrack
			runUpward(t, mode, func(ctx context.Context) error {
				lim := streampool.NewSemaphore(1)
				p := streampool.NewWave()
				outer := streampool.NewTaskLauncher(func(ctx context.Context) error {
					tr.enter()
					c := streampool.NewWave()
					inner := streampool.NewTaskLauncher(func(ctx context.Context) error {
						if mode == innerLimited {
							tr.enter()
							defer tr.exit()
						}
						return streampool.NewTaskLauncher(func(context.Context) error {
							tr.enter()
							defer tr.exit()
							time.Sleep(100 * time.Millisecond)
							return nil
						}).WithLimits(lim).In(p).Start(ctx)
					})
					if mode == innerLimited {
						inner = inner.WithLimits(lim)
					}
					tr.exit() // parked while driving C
					if err := inner.In(c).Start(ctx); err != nil {
						return err
					}
					err := c.CloseAndSkimAll(ctx)
					tr.enter() // reclaimed
					defer tr.exit()
					time.Sleep(100 * time.Millisecond)
					return err
				}).WithLimits(lim)
				if err := outer.In(p).Start(ctx); err != nil {
					return err
				}
				return p.CloseAndSkimAll(ctx)
			})
			if m := tr.max.Load(); m > 1 {
				t.Errorf("observed concurrency %d > permits 1", m)
			}
		})
	}
}

// T (limit L=1) drives C; a C body (no limits) submits an item up into P's
// skimmer, which is gated on L. T keeps its unit after C's drain. The top
// level drains P, so the handler runs there. Do the handler and T run at the
// same time on L's single permit?
func TestUpwardSkimOvershoot(t *testing.T) {
	for _, mode := range []string{"handler-late", "handler-during-reclaim"} {
		t.Run(mode, func(t *testing.T) {
			var tr concTrack
			runUpward(t, mode, func(ctx context.Context) error {
				lim := streampool.NewSemaphore(1)
				p := streampool.NewWave()
				sk := streampool.NewFnSkimmer(func(context.Context, bool, error) error {
					tr.enter()
					defer tr.exit()
					time.Sleep(100 * time.Millisecond)
					return nil
				}).WithLimits(lim).In(p)
				outer := streampool.NewTaskLauncher(func(ctx context.Context) error {
					tr.enter()
					c := streampool.NewWave()
					inner := streampool.NewTaskLauncher(func(ctx context.Context) error {
						return sk.Submit(ctx, true)
					})
					tr.exit() // parked while driving C
					if err := inner.In(c).Start(ctx); err != nil {
						return err
					}
					err := c.CloseAndSkimAll(ctx)
					tr.enter() // reclaimed
					defer tr.exit()
					time.Sleep(200 * time.Millisecond)
					return err
				}).WithLimits(lim)
				if err := outer.In(p).Start(ctx); err != nil {
					return err
				}
				if mode == "handler-during-reclaim" {
					time.Sleep(50 * time.Millisecond) // skim while T holds its reclaimed unit
				}
				return p.CloseAndSkimAll(ctx)
			})
			if m := tr.max.Load(); m > 1 {
				t.Errorf("observed concurrency %d > permits 1", m)
			}
		})
	}
}
