// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package storage_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/podplane/adapters/storage"
	"github.com/podplane/adapters/storage/memory"
	"github.com/podplane/adapters/storage/storagetest"
)

// basic hides a bucket's optional interfaces, so the helpers fall back to
// the Bucket methods.
type basic struct{ storage.Bucket }

// TestFallbacks checks Copy and DeleteBatch work on a bucket without native
// support.
func TestFallbacks(t *testing.T) {
	// The suite exercises Copy and DeleteBatch, so passing it with the
	// optional interfaces hidden checks the fallbacks.
	storagetest.Run(t, basic{&memory.Bucket{}})
}

// TestSupports checks Supports finds a bucket's optional interfaces, and not
// a wrapper's that hides them.
func TestSupports(t *testing.T) {
	b := &memory.Bucket{}
	tests := []struct {
		name   string
		bucket storage.Bucket
		want   bool
	}{
		{"native", b, true},
		{"hidden", basic{b}, false},
	}
	for _, tc := range tests {
		for _, f := range []storage.Feature{storage.FeatureCopy, storage.FeatureDeleteBatch} {
			if got := storage.Supports(tc.bucket, f); got != tc.want {
				t.Errorf("Supports(%s, %d) = %t, want %t", tc.name, f, got, tc.want)
			}
		}
	}
	if storage.Supports(b, storage.Feature(0)) {
		t.Error("Supports reported an unknown feature as supported")
	}
}

// failing fails Delete for keys that start with "fail".
type failing struct{ storage.Bucket }

// errInjected is the error failing's Delete returns.
var errInjected = errors.New("injected")

// Delete fails for keys that start with "fail".
func (f failing) Delete(ctx context.Context, key string, opts storage.DeleteOptions) error {
	if strings.HasPrefix(key, "fail") {
		return errInjected
	}
	return f.Bucket.Delete(ctx, key, opts)
}

// TestDeleteBatchReportsFailedKeys checks the fallback reports each key it
// couldn't delete.
func TestDeleteBatchReportsFailedKeys(t *testing.T) {
	b := failing{basic{&memory.Bucket{}}}
	for _, key := range []string{"ok", "fail-1", "fail-2"} {
		if _, err := storage.PutBytes(t.Context(), b, key, []byte(key), storage.PutOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	err := storage.DeleteBatch(t.Context(), b, []string{"ok", "fail-1", "fail-2"})
	var batchErr *storage.BatchDeleteError
	if !errors.As(err, &batchErr) {
		t.Fatalf("DeleteBatch returned %v, want a *BatchDeleteError", err)
	}
	if len(batchErr.Errs) != 2 || batchErr.Errs["fail-1"] == nil || batchErr.Errs["fail-2"] == nil {
		t.Errorf("BatchDeleteError.Errs = %v, want errors for fail-1 and fail-2 only", batchErr.Errs)
	}
	if !errors.Is(err, errInjected) {
		t.Error("errors.Is doesn't find the keys' errors in a BatchDeleteError")
	}
	if want := "deleting fail-1 and 1 other objects: injected"; err.Error() != want {
		t.Errorf("Error() = %q, want %q", err.Error(), want)
	}
	if _, err := b.Head(t.Context(), "ok"); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("Head(ok) after DeleteBatch returned %v, want ErrNotFound", err)
	}
}

// TestParseProvider checks every slug parses, and others fail listing the
// valid ones.
func TestParseProvider(t *testing.T) {
	for _, p := range storage.Providers() {
		if got, err := storage.ParseProvider(string(p)); err != nil || got != p {
			t.Errorf("ParseProvider(%q) = %q, %v, want %q", p, got, err, p)
		}
	}
	for _, s := range []string{"", "s3", "aws", "aws-secrets-manager", "AWS-S3"} {
		if _, err := storage.ParseProvider(s); err == nil || !strings.Contains(err.Error(), "aws-s3, google-cloud-storage") {
			t.Errorf("ParseProvider(%q) returned %v, want an error listing the valid slugs", s, err)
		}
	}
}
