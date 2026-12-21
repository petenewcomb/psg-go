// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package sim

// A SelfTime wait can end late: its goroutine waits for a processor, or for a
// netpoll or timer check. The pacer is meant to keep that overshoot bounded
// (docs/plan/intrinsic-resources.md), so the sim records each wait's
// overshoot and fails a run whose largest overshoot is over its profile's
// bound. A profile is one processor or more, with or without the race
// detector: their maximums differ by an order of magnitude.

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

// overshootBound is each profile's bound, indexed [oneProc][raceEnabled]. The
// two without the race detector are about three to five times the largest
// per-plan overshoot measured on daneel (88 processors) over 2,550 plans,
// alone and with 30 sim processes at once (2026-11-28): 5.6 ms (np) and 18 ms
// (1p). They stay below the starvation the pacer exists to stop: 10-78 ms
// netpoll lag at 88 processors, 1.2 s at one processor. The two with the race
// detector were set on 2026-12-16. Over the race gate's sequences on daneel
// on 2026-12-15 and 2026-12-16 the largest overshoot was 180 ms, but for one
// plan (0xef6302bdb7bad5f1, one processor): 267 ms in one sequence, and over
// the bound in 11 of 100 runs of that plan alone. The 2026-11-28 measurement
// gave 46 ms (np/race) and 28 ms (1p/race); the cause of the growth is not
// known.
var overshootBound = [2][2]time.Duration{
	{20 * time.Millisecond, 250 * time.Millisecond},
	{50 * time.Millisecond, 250 * time.Millisecond},
}

type selfTimeStat struct {
	n, want, got, maxOver atomic.Int64
}

// selfTimeStats is indexed by kind and by whether the wait saw one processor
// (GOMAXPROCS was 1 when it started or when it ended).
var selfTimeStats [SelfTimeSleep + 1][2]selfTimeStat

func recordSelfTime(ctx context.Context, kind SelfTimeKind, oneProc bool, want, got time.Duration) {
	p := 0
	if oneProc {
		p = 1
	}
	s := &selfTimeStats[kind][p]
	s.n.Add(1)
	s.want.Add(int64(want))
	s.got.Add(int64(got))
	over := int64(got - want)
	if got-want >= lateLog {
		trace.Logf(ctx, "sim.selftime", "LATE kind=%v oneProc=%v want=%v got=%v over=%v",
			kind, oneProc, want, got, got-want)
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
// processor or more, and "race" when the race detector is built in. The
// records are process-wide: with plans running at once, a run's report also
// holds the waits of the plans beside it.
func TakeSelfTimeReport() (string, error) {
	var b strings.Builder
	var errs []string
	race, ri := "", 0
	if raceEnabled {
		race, ri = "/race", 1
	}
	for k := range selfTimeStats {
		for p, procs := range [2]string{"np", "1p"} {
			s := &selfTimeStats[k][p]
			n := s.n.Swap(0)
			want, got, maxOver := s.want.Swap(0), s.got.Swap(0), time.Duration(s.maxOver.Swap(0))
			if n == 0 {
				continue
			}
			name := fmt.Sprintf("%v/%s%s", SelfTimeKind(k), procs, race)
			fmt.Fprintf(&b, " %s: n=%d want=%v got=%v meanOver=%v maxOver=%v",
				name, n, time.Duration(want), time.Duration(got), time.Duration((got-want)/n), maxOver)
			if bound := overshootBound[p][ri]; maxOver > bound {
				errs = append(errs, fmt.Sprintf("%s overshoot %v > bound %v", name, maxOver, bound))
			}
		}
	}
	if errs != nil {
		return b.String(), fmt.Errorf("self-time overshoot: %s", strings.Join(errs, "; "))
	}
	return b.String(), nil
}
