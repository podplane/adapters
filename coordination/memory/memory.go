// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package memory

import (
	"github.com/podplane/adapters/coordination"
	"github.com/podplane/adapters/storage/memory"
)

// New returns an empty in-memory Store, safe for concurrent use. It's
// coordination.FromBucket over a storage/memory Bucket, whose versions
// count writes, so no version repeats, even after a delete.
func New() coordination.Store {
	return coordination.FromBucket(&memory.Bucket{})
}
