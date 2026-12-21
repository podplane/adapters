// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package coordination

import (
	"fmt"
	"strings"
)

// Provider is a coordination provider's slug, as used in configuration. Its
// adapter package's name is the slug without hyphens. Object storage isn't
// one: wrap a storage.Bucket with FromBucket instead.
type Provider string

const (
	// AWSDynamoDB is Amazon DynamoDB, through the awsdynamodb package.
	AWSDynamoDB Provider = "aws-dynamodb"
	// GoogleFirestore is Firestore in native mode, through the
	// googlefirestore package.
	GoogleFirestore Provider = "google-firestore"
)

// Providers returns every coordination provider.
func Providers() []Provider {
	return []Provider{AWSDynamoDB, GoogleFirestore}
}

// ParseProvider returns the coordination provider whose slug is s. It
// rejects slugs from other categories, such as object storage providers.
func ParseProvider(s string) (Provider, error) {
	for _, p := range Providers() {
		if string(p) == s {
			return p, nil
		}
	}
	valid := make([]string, 0, len(Providers()))
	for _, p := range Providers() {
		valid = append(valid, string(p))
	}
	return "", fmt.Errorf("unknown coordination provider %q, expected one of: %s", s, strings.Join(valid, ", "))
}
