// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package storage_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/podplane/adapters/storage"
	"github.com/podplane/adapters/storage/memory"
	"github.com/podplane/adapters/storage/storagetest"
)

// TestWithPrefixConformance checks a prefixed bucket meets the Bucket
// contract, natively and through the fallbacks.
func TestWithPrefixConformance(t *testing.T) {
	t.Run("Native", func(t *testing.T) { storagetest.Run(t, storage.WithPrefix(&memory.Bucket{}, "tenant/")) })
	t.Run("Fallbacks", func(t *testing.T) { storagetest.Run(t, storage.WithPrefix(basic{&memory.Bucket{}}, "tenant/")) })
}

// TestWithPrefixKeys checks objects are stored under the prefix, and that
// callers see keys and prefixes without it.
func TestWithPrefixKeys(t *testing.T) {
	under := &memory.Bucket{}
	b := storage.WithPrefix(under, "tenant/")
	ctx := t.Context()
	for _, key := range []string{"a/1", "a/2", "b"} {
		info, err := storage.PutBytes(ctx, b, key, []byte(key), storage.PutOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if info.Key != key {
			t.Errorf("Put returned key %q, want %q", info.Key, key)
		}
	}
	if _, err := storage.PutBytes(ctx, under, "other/x", nil, storage.PutOptions{}); err != nil {
		t.Fatal(err)
	}

	if _, err := under.Head(ctx, "tenant/a/1"); err != nil {
		t.Errorf("object isn't stored under the prefix: %v", err)
	}
	page, err := b.List(ctx, storage.ListOptions{Delimiter: "/"})
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, obj := range page.Objects {
		keys = append(keys, obj.Key)
	}
	if !slices.Equal(keys, []string{"b"}) || !slices.Equal(page.Prefixes, []string{"a/"}) {
		t.Errorf("List returned keys %q and prefixes %q, want [b] and [a/]", keys, page.Prefixes)
	}
	if info, err := storage.Copy(ctx, b, "c", "b", storage.CopyOptions{}); err != nil || info.Key != "c" {
		t.Errorf("Copy returned %+v, %v, want key c", info, err)
	}
	if _, err := b.Head(ctx, "../other/x"); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("Head of a key outside the prefix returned %v, want ErrNotFound", err)
	}
}

// TestWithPrefixKeepsFeatures checks a prefixed bucket supports exactly the
// optional features of the bucket it wraps.
func TestWithPrefixKeepsFeatures(t *testing.T) {
	tests := []struct {
		name            string
		bucket          storage.Bucket
		copies, batches bool
	}{
		{"both", &memory.Bucket{}, true, true},
		{"copier", copierOnly{basic{&memory.Bucket{}}}, true, false},
		{"batch deleter", batchOnly{basic{&memory.Bucket{}}}, false, true},
		{"neither", basic{&memory.Bucket{}}, false, false},
	}
	for _, tc := range tests {
		b := storage.WithPrefix(tc.bucket, "p/")
		if got := storage.Supports(b, storage.FeatureCopy); got != tc.copies {
			t.Errorf("%s: Supports copy = %t, want %t", tc.name, got, tc.copies)
		}
		if got := storage.Supports(b, storage.FeatureDeleteBatch); got != tc.batches {
			t.Errorf("%s: Supports batch delete = %t, want %t", tc.name, got, tc.batches)
		}
	}
	if b := (&memory.Bucket{}); storage.WithPrefix(b, "") != storage.Bucket(b) {
		t.Error("WithPrefix with an empty prefix wrapped the bucket, want it returned as is")
	}
}

// TestWithPrefixBatchErrors checks keys a native batch delete couldn't
// delete are reported without the prefix.
func TestWithPrefixBatchErrors(t *testing.T) {
	b := storage.WithPrefix(failingBatch{basic{&memory.Bucket{}}}, "p/")
	err := storage.DeleteBatch(t.Context(), b, []string{"x", "y"})
	var batchErr *storage.BatchDeleteError
	if !errors.As(err, &batchErr) {
		t.Fatalf("DeleteBatch returned %v, want a *BatchDeleteError", err)
	}
	for _, key := range []string{"x", "y"} {
		if !errors.Is(batchErr.Errs[key], errInjected) {
			t.Errorf("failure for %s is %v, want the injected error", key, batchErr.Errs[key])
		}
	}
}

// copierOnly adds native copy to a bucket.
type copierOnly struct{ storage.Bucket }

// Copy copies with the fallback, standing in for a native copy.
func (c copierOnly) Copy(ctx context.Context, dst, src string, opts storage.CopyOptions) (storage.ObjectInfo, error) {
	return storage.Copy(ctx, c.Bucket, dst, src, opts)
}

// batchOnly adds native batch deletes to a bucket.
type batchOnly struct{ storage.Bucket }

// DeleteBatch deletes with the fallback, standing in for a native batch.
func (d batchOnly) DeleteBatch(ctx context.Context, keys []string) error {
	return storage.DeleteBatch(ctx, d.Bucket, keys)
}

// failingBatch has a native batch delete that fails every key.
type failingBatch struct{ storage.Bucket }

// DeleteBatch fails every key with errInjected.
func (failingBatch) DeleteBatch(_ context.Context, keys []string) error {
	errs := make(map[string]error, len(keys))
	for _, key := range keys {
		errs[key] = errInjected
	}
	return &storage.BatchDeleteError{Errs: errs}
}
