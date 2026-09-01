// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package workq

import (
	"github.com/petenewcomb/streampool/internal/rdvq"
)

// Specialization of [rdvq.Queue] for [Work].
type Pending[N Notification] = rdvq.Queue[Work[N]]

// See [rdvq.PushSelectFunc]
type PushSelectFunc[N Notification] = rdvq.PushSelectFunc[Work[N]]

// See [rdvq.PopSelectFunc]
type PopSelectFunc[N Notification] = rdvq.PopSelectFunc[Work[N]]

// See [rdvq.WaitSelectFunc]
type WaitSelectFunc[N Notification] = rdvq.WaitSelectFunc[N]
