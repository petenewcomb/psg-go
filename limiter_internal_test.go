// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/petenewcomb/streampool/internal/permits"
	"github.com/petenewcomb/streampool/internal/rdvq"
	"github.com/stretchr/testify/require"
)

// These tests cover the streampool-specific limiter pieces: the
// semaphoreResource as a permits resource and the SetMaxConcurrency
// capacity-raise wake. The admission lifecycle itself (reserve / register /
// claim / park / return) is exercised by the internal/permits package's own
// tests.

func TestSemaphoreResource_Accounting(t *testing.T) {
	chk := require.New(t)
	l := NewSemaphore(2)
	p := l.pool

	chk.Equal(1, p.TryReserve(1))
	p.ClaimPrivate(1)
	chk.Equal(1, p.TryReserve(1), "second unit fits under limit 2")
	p.ClaimPrivate(1)
	chk.Zero(p.TryReserve(1), "third must miss at limit 2")

	p.Release(1)
	chk.Equal(1, p.TryReserve(1), "a freed unit is reusable")
	p.ClaimPrivate(1)

	p.Release(1)
	p.Release(1)
}

func TestSemaphoreResource_ZeroBlocksAll(t *testing.T) {
	chk := require.New(t)
	l := NewSemaphore(0)
	chk.Zero(l.pool.TryReserve(1), "limit 0 blocks every reserve")
}

func TestSemaphoreResource_Unlimited(t *testing.T) {
	chk := require.New(t)
	l := NewSemaphore(-1)
	for range 100 {
		chk.Equal(1, l.pool.TryReserve(1), "unlimited never misses")
		l.pool.ClaimPrivate(1)
	}
	for range 100 {
		l.pool.Release(1)
	}
}

// blockingAdmit is the tests' blocking admission against a Limiter's pool:
// the production protocol — reserve, register a short draw, park on a waiter
// armed as the demand's attendant until the completion wake reports the
// reservation whole, then claim at the run boundary.
func blockingAdmit(
	ctx context.Context, p *permits.Pool, al *permits.AccountList, d *permits.Demand, w int,
) error {
	drawn := p.TryReserve(w)
	if drawn == w {
		p.ClaimPrivate(w)
		return nil
	}
	a, _ := al.Install(p)
	p.Register(d, a, w, drawn, 0)
	var waiter rdvq.Waiter[permits.Wake]
	waiter.Init()
	for {
		if err := d.Refused(); err != nil {
			return err
		}
		if d.Satisfied() {
			cl := p.ClaimRegistered(d)
			if cl == nil {
				if err := d.Refused(); err != nil {
					return err
				}
				return nil
			}
			claimed, err := p.AwaitClaim(cl, ctx.Done())
			switch {
			case claimed:
				return nil
			case err != nil:
				return err
			default:
				p.Depart(nil, cl)
				return ctx.Err()
			}
		}
		selected, ctxDone := false, false
		n, received := waiter.WaitFunc(
			func() bool {
				d.SetAttendant(presentAttendant[*rdvq.Waiter[permits.Wake]]{&waiter})
				return !d.Satisfied() && d.Refused() == nil
			},
			func(ch <-chan permits.Wake) (permits.Wake, bool) {
				select {
				case n := <-ch:
					selected = true
					return n, true
				case <-ctx.Done():
					ctxDone = true
					return permits.Wake{}, false
				}
			},
		)
		if received && !selected {
			n.Forward() // received late, as the park withdrew
		}
		if ctxDone {
			p.Depart(d, nil)
			return ctx.Err()
		}
	}
}

func TestSetMaxConcurrency_RaiseWakesParkedWaiter(t *testing.T) {
	chk := require.New(t)
	l := NewSemaphore(0) // start blocked

	acquired := make(chan struct{})
	var acqErr error
	go func() {
		// Parks on the pool until SetMaxConcurrency raises the ceiling and
		// the raise's sweep completes the reservation.
		var al permits.AccountList
		d := permits.NewDemand()
		err := blockingAdmit(context.Background(), l.pool, &al, d, 1)
		acqErr = err
		if err == nil {
			l.pool.Release(1)
		}
		d.Free()
		al.CloseAndSettle()
		al.Reset()
		close(acquired) // the close happens-before the main goroutine's read of acqErr
	}()

	// Let the goroutine reach the park before raising.
	select {
	case <-acquired:
		t.Fatal("acquired before capacity was raised")
	case <-time.After(20 * time.Millisecond):
	}

	SetMaxConcurrency(l, 1)

	select {
	case <-acquired:
	case <-time.After(2 * time.Second):
		t.Fatal("raising the ceiling did not wake the parked waiter")
	}
	chk.NoError(acqErr)
}

func TestSetMaxConcurrency_PanicsOnUnlimitedLimiter(t *testing.T) {
	require.Panics(t, func() { SetMaxConcurrency(Limiter{}, 1) },
		"SetMaxConcurrency on the zero (unlimited) Limiter must panic")
}

// A capacity raise frees MULTIPLE units at once. The raise's sweep delivers
// into every standing shortfall in one pass (spill past satisfied entries),
// so all newly satisfiable parked waiters admit from the single capacity
// event. Waiters hold their units until everyone is in, so the raise is the
// only capacity source.
func TestSetMaxConcurrency_RaiseAdmitsAllParkedWaiters(t *testing.T) {
	chk := require.New(t)
	const raised = 3
	l := NewSemaphore(0) // start fully blocked; nothing checked out

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	admitted := make(chan struct{}, raised)
	holdRelease := make(chan struct{})
	errs := make(chan error, raised)
	var wg sync.WaitGroup
	for range raised {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var al permits.AccountList
			d := permits.NewDemand()
			err := blockingAdmit(ctx, l.pool, &al, d, 1)
			if err != nil {
				errs <- err
				d.Free()
				al.CloseAndSettle()
				al.Reset()
				return
			}
			admitted <- struct{}{}
			<-holdRelease
			l.pool.Release(1)
			d.Free()
			al.CloseAndSettle()
			al.Reset()
		}()
	}

	// Let the waiters park, then open all three slots in one raise.
	time.Sleep(50 * time.Millisecond)
	SetMaxConcurrency(l, raised)

	for i := range raised {
		select {
		case <-admitted:
		case err := <-errs:
			chk.NoError(err, "waiter %d failed instead of admitting", i)
		case <-time.After(20 * time.Second):
			chk.FailNowf("under-notified", "only %d of %d waiters admitted after the raise", i, raised)
		}
	}
	close(holdRelease)
	wg.Wait()
}

// The plain semaphore's Discount answer is wait for every ask — the
// DiscountingResource middle verdict (0, nil): the party keeps waiting, no
// discount, no failure, and no commitment. Paused and over-committed alike.
func TestSemaphoreDiscountPolicy(t *testing.T) {
	chk := require.New(t)
	r := &semaphoreResource{}

	r.maxConcurrency.Store(0)
	discount, err := r.Discount(3, 0)
	chk.Zero(discount)
	chk.NoError(err, "paused: wait, not a refusal")

	r.maxConcurrency.Store(2)
	discount, err = r.Discount(3, 0)
	chk.Zero(discount)
	chk.NoError(err, "a plain semaphore never refuses any weight")
}
