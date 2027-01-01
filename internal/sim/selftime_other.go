// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

//go:build !linux

package sim

import "time"

// defaultKindProbs is the SelfTime kind mix where no kernel timer exists:
// Kernel gets no weight and part of its share goes to Sleep, so bodies still
// wake for real now and then.
const (
	defaultSpinProb   = 0.8
	defaultKernelProb = 0
	defaultSleepProb  = 0.2
)

var defaultKindProbs = map[SelfTimeKind]float64{
	SelfTimeSpin:   defaultSpinProb,
	SelfTimeKernel: defaultKernelProb,
	SelfTimeSleep:  defaultSleepProb,
}

// kernelWait has no kernel timer to block on here; it spins instead.
func kernelWait(d time.Duration) { spinFor(d) }
