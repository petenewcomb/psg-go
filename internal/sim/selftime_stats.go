// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package sim

// A SelfTime wait can end late: its goroutine waits for a processor, or for a
// netpoll or timer check. The pacer is meant to keep that overshoot bounded
// (docs/plan/intrinsic-resources.md), so the sim records each wait's
// overshoot and fails a run whose largest overshoot is over its profile's
// bound. A profile is one processor or more, with or without the race
// detector, and with or without a clear of the detector's memory during the
// wait: their maximums differ by an order of magnitude.

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/petenewcomb/streampool/internal/trace"
)

// lateLog is the overshoot from which a wait is logged to the trace.
const lateLog = 5 * time.Millisecond

// The bounds without the race detector are about three to five times the largest
// per-plan overshoot measured on daneel (88 processors) over 2,550 plans, alone
// and with 30 sim processes at once (2026-11-28): 5.6 ms (np) and 18 ms (1p).
// They stay below the starvation the pacer exists to stop: 10-78 ms netpoll lag
// at 88 processors, 1.2 s at one processor.
//
// With the race detector, the bounds for waits without a clear are about 1.4
// (np) and two (1p) times the largest overshoot of 50 sequences on daneel
// (2026-12-23): 71 ms and 96 ms. A clear takes longer the more memory the process
// has used, 199 ms at most in those sequences, so raceClearBound only catches a
// wait that hardly ends. It also holds where clears are not known.
const (
	npBound          = 20 * time.Millisecond
	oneProcBound     = 50 * time.Millisecond
	raceBound        = 100 * time.Millisecond
	raceOneProcBound = 200 * time.Millisecond
	raceClearBound   = 2 * time.Second
)

func overshootBound(oneProc, cleared bool) time.Duration {
	switch {
	case raceEnabled && (cleared || !raceClearsKnown):
		return raceClearBound
	case raceEnabled && oneProc:
		return raceOneProcBound
	case raceEnabled:
		return raceBound
	case oneProc:
		return oneProcBound
	}
	return npBound
}

type selfTimeStat struct {
	n, want, got, maxOver atomic.Int64
}

// selfTimeStats is indexed by kind, by whether the wait saw one processor
// (GOMAXPROCS was 1 when it started or when it ended), and by whether the race
// detector cleared its memory during the wait.
var selfTimeStats [SelfTimeSleep + 1][2][2]selfTimeStat

func recordSelfTime(ctx context.Context, kind SelfTimeKind, oneProc, cleared bool, want, got time.Duration) {
	p, c := 0, 0
	if oneProc {
		p = 1
	}
	if cleared {
		c = 1
	}
	s := &selfTimeStats[kind][p][c]
	s.n.Add(1)
	s.want.Add(int64(want))
	s.got.Add(int64(got))
	over := int64(got - want)
	if got-want >= lateLog {
		trace.Logf(ctx, "sim.selftime", "LATE kind=%v oneProc=%v cleared=%v want=%v got=%v over=%v",
			kind, oneProc, cleared, want, got, got-want)
	}
	for {
		m := s.maxOver.Load()
		if over <= m || s.maxOver.CompareAndSwap(m, over) {
			return
		}
	}
}

// TakeSelfTimeReport returns the waits recorded since the last call and
// clears them, with an error naming each profile whose largest overshoot is
// over its bound. Each entry names its profile: the kind, "1p" or "np" for one
// processor or more, "race" when the race detector is built in, and "clear"
// when the detector cleared its memory during the wait. The
// records are process-wide: with plans running at once, a run's report also
// holds the waits of the plans beside it.
func TakeSelfTimeReport() (string, error) {
	var b strings.Builder
	var errs []string
	race := ""
	if raceEnabled {
		race = "/race"
	}
	for k := range selfTimeStats {
		for p, procs := range [2]string{"np", "1p"} {
			for c, clear := range [2]string{"", "/clear"} {
				s := &selfTimeStats[k][p][c]
				n := s.n.Swap(0)
				want, got, maxOver := s.want.Swap(0), s.got.Swap(0), time.Duration(s.maxOver.Swap(0))
				if n == 0 {
					continue
				}
				name := fmt.Sprintf("%v/%s%s%s", SelfTimeKind(k), procs, race, clear)
				fmt.Fprintf(&b, " %s: n=%d want=%v got=%v meanOver=%v maxOver=%v",
					name, n, time.Duration(want), time.Duration(got), time.Duration((got-want)/n), maxOver)
				if bound := overshootBound(p == 1, c == 1); maxOver > bound {
					errs = append(errs, fmt.Sprintf("%s overshoot %v > bound %v", name, maxOver, bound))
				}
			}
		}
	}
	if errs != nil {
		return b.String(), fmt.Errorf("self-time overshoot: %s", strings.Join(errs, "; "))
	}
	return b.String(), nil
}
