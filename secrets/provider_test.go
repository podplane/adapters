// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package secrets_test

import (
	"strings"
	"testing"

	"github.com/podplane/adapters/secrets"
)

// TestParseProvider checks every slug parses, and others fail listing the
// valid ones.
func TestParseProvider(t *testing.T) {
	for _, p := range secrets.Providers() {
		if got, err := secrets.ParseProvider(string(p)); err != nil || got != p {
			t.Errorf("ParseProvider(%q) = %q, %v, want %q", p, got, err, p)
		}
	}
	for _, s := range []string{"", "aws", "gcp", "aws-s3", "OpenBao"} {
		if _, err := secrets.ParseProvider(s); err == nil || !strings.Contains(err.Error(), "aws-secrets-manager, aws-parameter-store, google-secret-manager, azure-key-vault, openbao, vault") {
			t.Errorf("ParseProvider(%q) returned %v, want an error listing the valid slugs", s, err)
		}
	}
}
