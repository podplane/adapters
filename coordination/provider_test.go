// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package coordination_test

import (
	"strings"
	"testing"

	"github.com/podplane/adapters/coordination"
)

// TestParseProvider checks every slug parses, and others fail listing the
// valid ones.
func TestParseProvider(t *testing.T) {
	for _, p := range coordination.Providers() {
		if got, err := coordination.ParseProvider(string(p)); err != nil || got != p {
			t.Errorf("ParseProvider(%q) = %q, %v, want %q", p, got, err, p)
		}
	}
	for _, s := range []string{"", "dynamodb", "aws-s3", "AWS-DynamoDB"} {
		if _, err := coordination.ParseProvider(s); err == nil || !strings.Contains(err.Error(), "aws-dynamodb, google-firestore") {
			t.Errorf("ParseProvider(%q) returned %v, want an error listing the valid slugs", s, err)
		}
	}
}
