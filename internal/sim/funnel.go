// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package sim

import (
	"fmt"
	"time"
)

//nolint:mnd // default configuration
var defaultFunnelConfig = FunnelConfig{
	Count: BiasedIntConfig{Min: 1, Med: 5, Max: 20},
	Accumulate: FuncConfig{
		SelfTime: defaultSelfTime(BiasedDurationConfig{Min: 0, Med: 1 * time.Microsecond, Max: 1 * time.Millisecond}),
		Subjob: FuncSubjobConfig{
			Add: BiasedBoolConfig{Probability: 0.01},
		},
		ReturnErrorProb: 0.05,
	},
	Flush: FuncConfig{
		SelfTime: defaultSelfTime(BiasedDurationConfig{Min: 0, Med: 1 * time.Microsecond, Max: 1 * time.Millisecond}),
		Subjob: FuncSubjobConfig{
			Add: BiasedBoolConfig{Probability: 0.01},
		},
		ReturnErrorProb: 0.05,
	},
	ScatterCount: BiasedIntConfig{Min: 0, Med: 1, Max: 3},
	Multi:        BiasedBoolConfig{Probability: 0.5},
	FlushDelay: FlushDelayConfig{
		Add:      BiasedBoolConfig{Probability: 0.25},
		Duration: BiasedDurationConfig{Min: 1 * time.Microsecond, Med: 500 * time.Microsecond, Max: 100 * time.Millisecond},
	},
}

// maxFlushLateness bounds the start of a flush that has a deadline,
// counted from the moment it could run: its deadline, or the end of its
// instance's last accumulate or of the wave's flush before it, if that is later. It only has to tell a slow
// machine from a deadline that nothing serves, so it is generous.
const maxFlushLateness = 1 * time.Second

type FunnelConfig struct {
	Count        BiasedIntConfig
	Accumulate   FuncConfig
	Flush        FuncConfig
	ScatterCount BiasedIntConfig
	// Multi is the probability that a Funnel may have several instances.
	Multi      BiasedBoolConfig
	FlushDelay FlushDelayConfig
}

// FlushDelayConfig controls the flush deadlines: Add is the probability that a
// Funnel has one, Duration how long after an instance's first value it falls. A
// late flush shows only while its wave stays open, since the end of a wave
// flushes every instance: a [Lull] longer than maxFlushLateness is what lets a
// deadline that nothing serves be seen.
type FlushDelayConfig struct {
	Add      BiasedBoolConfig
	Duration BiasedDurationConfig
}

// Funnel represents a simulated stateful aggregation op. Accumulate
// is invoked per input via the Pool's funnel-pool workers; Flush is
// invoked on op-close (and may also be invoked mid-stream if Accumulate
// requests it through the API). No FlushHandler field — downstream
// routing happens via explicit Submit steps inside Accumulate's or
// Flush's body.
type Funnel struct {
	ID    int
	Depth int
	// Multi is whether the Funnel is a NewMultiFunnel, not a NewFunnel.
	Multi bool
	// FlushDelay is the time from an instance's first value to its flush
	// deadline; zero for no deadline.
	FlushDelay   time.Duration
	Accumulate   *Func
	Flush        *Func
	pathDuration time.Duration
}

func (c *Funnel) PathDuration() time.Duration {
	return c.pathDuration
}

// Format implements fmt.Formatter for pretty-printing.
func (c *Funnel) Format(fs fmt.State, verb rune) {
	if verb != 'v' {
		panic("unsupported verb")
	}
	if fs.Flag('#') {
		c.Dump(fs, "")
	} else {
		_, _ = fmt.Fprintf(fs, "Funnel#%d", c.ID)
	}
}

func (c *Funnel) Dump(fs fmt.State, indent string) {
	name := fmt.Sprint(c)
	_, _ = fmt.Fprintf(fs, "%s: depth=%d multi=%v flushDelay=%v\n%s",
		name, c.Depth, c.Multi, c.FlushDelay, indent)
	c.Accumulate.Dump(fs, indent, name+".Accumulate")
	_, _ = fmt.Fprintf(fs, "\n%s", indent)
	c.Flush.Dump(fs, indent, name+".Flush")
	_, _ = fmt.Fprintf(fs, "\n%s%s ends at %v", indent, name, c.pathDuration)
}
