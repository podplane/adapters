// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package memory_test

import (
	"testing"

	"github.com/podplane/adapters/secrets/memory"
	"github.com/podplane/adapters/secrets/secretstest"
)

// TestStore runs the conformance tests against the in-memory Store.
func TestStore(t *testing.T) {
	secretstest.Run(t, &memory.Store{}, memory.PortableNames, secretstest.Options{})
}
