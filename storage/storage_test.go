// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package storage_test

import (
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"testing"

	"github.com/podplane/adapters/storage"
)

// TestNotFoundErrors checks missing objects and buckets match
// fs.ErrNotExist, while staying distinct from each other.
func TestNotFoundErrors(t *testing.T) {
	object := fmt.Errorf("get key: %w", storage.ErrNotFound)
	bucket := fmt.Errorf("list: %w", storage.ErrBucketNotFound)
	if !errors.Is(object, fs.ErrNotExist) || !errors.Is(bucket, fs.ErrNotExist) {
		t.Error("ErrNotFound or ErrBucketNotFound doesn't match fs.ErrNotExist")
	}
	if errors.Is(bucket, storage.ErrNotFound) || errors.Is(object, storage.ErrBucketNotFound) {
		t.Error("ErrNotFound and ErrBucketNotFound match each other")
	}
	if errors.Is(fs.ErrNotExist, storage.ErrNotFound) {
		t.Error("fs.ErrNotExist matches ErrNotFound, want only the reverse")
	}
}

// TestETag checks versions are quoted once, and weak tags are left alone.
func TestETag(t *testing.T) {
	tests := map[storage.Version]string{
		"":         "",
		"123":      `"123"`,
		`"9b2cf5"`: `"9b2cf5"`,
		`W/"weak"`: `W/"weak"`,
		`"abc-2"`:  `"abc-2"`,
	}
	for v, want := range tests {
		if got := storage.ETag(v); got != want {
			t.Errorf("ETag(%q) = %q, want %q", v, got, want)
		}
	}
}

// TestValidateMetadata checks metadata every provider can store passes, and
// anything one would change or reject fails.
func TestValidateMetadata(t *testing.T) {
	valid := []map[string]string{
		nil,
		{"podplane-seed": "complete"},
		{"a": "", "b-2": "Mixed Case ~!@#"},
		{"k": strings.Repeat("x", storage.MaxMetadataSize-1)},
	}
	for _, md := range valid {
		if err := storage.ValidateMetadata(md); err != nil {
			t.Errorf("ValidateMetadata(%v): %v", md, err)
		}
	}
	invalid := []map[string]string{
		{"": "x"},
		{"Upper": "x"},
		{"under_score": "x"},
		{"dot.ted": "x"},
		{"k": "café"},
		{"k": "new\nline"},
		{"k": " leading"},
		{"k": "trailing "},
		{"k": strings.Repeat("x", storage.MaxMetadataSize)},
	}
	for _, md := range invalid {
		if err := storage.ValidateMetadata(md); !errors.Is(err, storage.ErrInvalidMetadata) {
			t.Errorf("ValidateMetadata(%q) returned %v, want ErrInvalidMetadata", md, err)
		}
	}
}
