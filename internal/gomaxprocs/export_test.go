// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package gomaxprocs

const RefreshPeriod = refreshPeriod

// Armed reports whether the refresh timer is running.
func Armed() bool { return armed.Load() }
