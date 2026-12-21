// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package sim

import (
	"fmt"
	"math"
	"time"
)

// BiasedIntConfig describes an integer draw on [Min, Max] whose median is
// Med; see [Rand.aroundMedian].
type BiasedIntConfig struct {
	Min int
	Med int
	Max int
}

func (c *BiasedIntConfig) Draw(r *Rand) int {
	if c.Med < c.Min || c.Max < c.Med {
		panic(fmt.Sprint("invalid BiasedIntConfig:", *c))
	}
	v := int(math.Round(r.aroundMedian(float64(c.Min), float64(c.Med), float64(c.Max))))
	return max(c.Min, min(c.Max, v))
}

// BiasedDurationConfig describes a duration draw on [Min, Max] whose median
// is Med, measured in ratios ([Rand.aroundMedianLog]): the draw is as likely
// to fall at a tenth of Med as at ten times it, up to the bounds. A Min of
// zero means the draw may be as short as the unit, one nanosecond.
type BiasedDurationConfig struct {
	Min time.Duration
	Med time.Duration
	Max time.Duration
}

func (c *BiasedDurationConfig) Draw(r *Rand) time.Duration {
	if c.Med < c.Min || c.Max < c.Med {
		panic(fmt.Sprint("invalid BiasedDurationConfig:", *c))
	}
	lo := float64(max(c.Min, 1))
	med := max(float64(c.Med), lo)
	v := time.Duration(math.Round(r.aroundMedianLog(lo, med, float64(c.Max))))
	return max(c.Min, min(c.Max, v))
}

// BiasedBoolConfig describes a boolean draw that is true with Probability.
type BiasedBoolConfig struct {
	Probability float64
}

func (c BiasedBoolConfig) Draw(r *Rand) bool {
	switch {
	case c.Probability <= 0:
		return false
	case c.Probability >= 1:
		return true
	}
	return r.Float64() < c.Probability
}
