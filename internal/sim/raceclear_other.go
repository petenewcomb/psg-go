// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

//go:build !race || !linux || !amd64

package sim

const raceClearsKnown = false

func raceClears() int64 { return 0 }
