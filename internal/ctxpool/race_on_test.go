// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

//go:build race

package ctxpool_test

import "github.com/petenewcomb/streampool/internal/ctxpool"

const raceEnabled = true

// Most tests of this package are about the reuse.
func init() { ctxpool.Reuse = true }
