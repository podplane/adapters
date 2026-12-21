// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package memory_test

import (
	"testing"

	"github.com/podplane/adapters/storage/memory"
	"github.com/podplane/adapters/storage/storagetest"
)

// TestBucket runs the conformance tests against the in-memory Bucket.
func TestBucket(t *testing.T) {
	storagetest.Run(t, &memory.Bucket{})
}
