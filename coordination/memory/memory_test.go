// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package memory_test

import (
	"testing"

	"github.com/podplane/adapters/coordination/coordinationtest"
	"github.com/podplane/adapters/coordination/memory"
)

// TestStore runs the conformance tests against the in-memory Store, and so
// against coordination.FromBucket.
func TestStore(t *testing.T) {
	coordinationtest.Run(t, memory.New())
}
