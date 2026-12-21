// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package secrets_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/podplane/adapters/secrets"
)

// TestValidateName checks names at and past each limit, and each character
// rule.
func TestValidateName(t *testing.T) {
	seg := func(n int) string { return strings.Repeat("a", n) }
	segments := func(n int) string { return strings.Repeat("a/", n-1) + "a" }
	valid := []string{
		"a",
		"github-private-key",
		"prod-cluster/platform-aok/aok-source-controller/github-private-key",
		"0/9-z",
		seg(63),
		segments(15),
		seg(63) + "/" + seg(63) + "/" + seg(63) + "/" + seg(61) + "/a", // 255 bytes.
	}
	invalid := []string{
		"",
		"Upper",
		"under_score",
		"has space",
		"dot.ted",
		"-lead",
		"trail-",
		"double--hyphen",
		"/leading-slash",
		"trailing-slash/",
		"a//b",
		"café",
		seg(64),
		segments(16),
		seg(63) + "/" + seg(63) + "/" + seg(63) + "/" + seg(62) + "/a", // 256 bytes.
	}
	for _, name := range valid {
		if err := secrets.ValidateName(name); err != nil {
			t.Errorf("ValidateName(%q) = %v, want nil", name, err)
		}
	}
	for _, name := range invalid {
		if err := secrets.ValidateName(name); !errors.Is(err, secrets.ErrInvalidName) {
			t.Errorf("ValidateName(%q) = %v, want ErrInvalidName", name, err)
		}
	}
}
