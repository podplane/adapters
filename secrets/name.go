// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package secrets

import (
	"errors"
	"fmt"
	"strings"
)

// Limits on secret names, which every provider can hold.
const (
	// MaxNameLength is a name's most bytes, Google Secret Manager's limit.
	MaxNameLength = 255
	// MaxSegmentLength is a segment's most bytes, a DNS label's limit.
	MaxSegmentLength = 63
	// MaxSegments is a name's most segments, Parameter Store's hierarchy
	// limit.
	MaxSegments = 15
)

// ErrInvalidName means a name doesn't follow ValidateName's rules.
var ErrInvalidName = errors.New("invalid secret name")

// ValidateName reports whether name is a valid secret name: one or more
// segments separated by "/", each of lowercase letters, digits and hyphens,
// not starting or ending with a hyphen or containing "--". It returns an
// error matching ErrInvalidName if not.
func ValidateName(name string) error {
	if name == "" {
		return fmt.Errorf("%w: name is empty", ErrInvalidName)
	}
	if len(name) > MaxNameLength {
		return fmt.Errorf("%w: %q is longer than %d bytes", ErrInvalidName, name, MaxNameLength)
	}
	segments := strings.Split(name, "/")
	if len(segments) > MaxSegments {
		return fmt.Errorf("%w: %q has more than %d segments", ErrInvalidName, name, MaxSegments)
	}
	for _, s := range segments {
		if !validSegment(s) {
			return fmt.Errorf("%w: segment %q of %q must be 1 to %d lowercase letters, digits and hyphens, not starting or ending with a hyphen or containing \"--\"", ErrInvalidName, s, name, MaxSegmentLength)
		}
	}
	return nil
}

// validSegment reports whether s is a lowercase DNS label without "--".
func validSegment(s string) bool {
	if s == "" || len(s) > MaxSegmentLength || s[0] == '-' || s[len(s)-1] == '-' || strings.Contains(s, "--") {
		return false
	}
	for _, c := range []byte(s) {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}
