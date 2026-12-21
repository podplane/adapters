// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package coordination_test

import (
	"testing"

	"github.com/podplane/adapters/coordination"
	"github.com/podplane/adapters/coordination/coordinationtest"
	"github.com/podplane/adapters/storage/filesystem"
)

// TestFromBucketFilesystem runs the conformance tests against FromBucket
// over the filesystem provider, whose file name limits MaxSegmentLength is
// chosen to fit.
func TestFromBucketFilesystem(t *testing.T) {
	b, err := filesystem.New(filesystem.Config{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	coordinationtest.Run(t, coordination.FromBucket(b))
}
