// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package storage

import (
	"fmt"
	"maps"
	"slices"
)

// MaxMetadataSize is the most bytes an object's custom metadata may hold,
// counting every key and value. It's S3's limit; Google Cloud Storage
// allows more.
const MaxMetadataSize = 2048

// ValidateMetadata checks that md is custom metadata every provider stores
// and returns unchanged. Keys must be lowercase ASCII letters, digits and
// hyphens, because S3 lowercases them. Values must be printable ASCII
// without leading or trailing spaces, which HTTP would strip. Together they
// must fit in MaxMetadataSize bytes. It returns an error wrapping
// ErrInvalidMetadata if they don't.
func ValidateMetadata(md map[string]string) error {
	size := 0
	for _, key := range slices.Sorted(maps.Keys(md)) {
		value := md[key]
		if !validMetadataKey(key) {
			return fmt.Errorf("%w: key %q must be lowercase letters, digits and hyphens", ErrInvalidMetadata, key)
		}
		if !validMetadataValue(value) {
			return fmt.Errorf("%w: value of %s must be printable ASCII without leading or trailing spaces", ErrInvalidMetadata, key)
		}
		size += len(key) + len(value)
	}
	if size > MaxMetadataSize {
		return fmt.Errorf("%w: %d bytes, more than the limit of %d", ErrInvalidMetadata, size, MaxMetadataSize)
	}
	return nil
}

// validMetadataKey reports whether key is a non-empty run of lowercase
// letters, digits and hyphens.
func validMetadataKey(key string) bool {
	if key == "" {
		return false
	}
	for _, c := range []byte(key) {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}

// validMetadataValue reports whether value is printable ASCII that doesn't
// start or end with a space.
func validMetadataValue(value string) bool {
	if value == "" {
		return true
	}
	if value[0] == ' ' || value[len(value)-1] == ' ' {
		return false
	}
	for _, c := range []byte(value) {
		if c < ' ' || c > '~' {
			return false
		}
	}
	return true
}
