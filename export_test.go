// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

// PermitWaiting returns how many tasks and accumulates of r wait for a permit.
func PermitWaiting(r *Regulator) int { return int(r.permitWaiting.count.Load()) }
