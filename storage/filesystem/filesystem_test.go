// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package filesystem

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/podplane/adapters/storage"
	"github.com/podplane/adapters/storage/storagetest"
)

// newBucket returns a Bucket in a new temporary directory.
func newBucket(t *testing.T) *Bucket {
	t.Helper()
	b, err := New(Config{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestBucket runs the conformance tests against a Bucket.
func TestBucket(t *testing.T) {
	storagetest.Run(t, newBucket(t))
}

// TestSharedDirectory checks two Buckets on one directory, as two processes
// would have, see each other's writes and honour each other's conditions.
func TestSharedDirectory(t *testing.T) {
	dir := t.TempDir()
	a, err := New(Config{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	b, err := New(Config{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	info, err := storage.PutBytes(t.Context(), a, "lease", []byte("a"), storage.PutOptions{IfNotExist: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := storage.PutBytes(t.Context(), b, "lease", []byte("b"), storage.PutOptions{IfNotExist: true}); !errors.Is(err, storage.ErrPreconditionFailed) {
		t.Errorf("creating an object the other Bucket created returned %v, want ErrPreconditionFailed", err)
	}
	if _, err := storage.PutBytes(t.Context(), b, "lease", []byte("b"), storage.PutOptions{IfMatch: info.Version}); err != nil {
		t.Errorf("writing with the other Bucket's version: %v", err)
	}
	if data, _, err := storage.ReadAll(t.Context(), a, "lease"); err != nil || string(data) != "b" {
		t.Errorf("reading the other Bucket's write returned %q, %v, want %q", data, err, "b")
	}
}

// TestKeysThatCollideAsPaths checks keys that would clash as plain paths,
// such as a key and a key under it, are separate objects.
func TestKeysThatCollideAsPaths(t *testing.T) {
	b := newBucket(t)
	keys := []string{"a", "a/b", "a/", "a//b", ".", "..", "./x", "../x", "a~/b", "%", "%41", "dir~", "-~."}
	for _, key := range keys {
		if _, err := storage.PutBytes(t.Context(), b, key, []byte(key), storage.PutOptions{IfNotExist: true}); err != nil {
			t.Fatalf("Put(%q): %v", key, err)
		}
	}
	for _, key := range keys {
		if data, _, err := storage.ReadAll(t.Context(), b, key); err != nil || string(data) != key {
			t.Errorf("Get(%q) returned %q, %v, want %q", key, data, err, key)
		}
	}
	var got []string
	for obj, err := range storage.Objects(t.Context(), b, storage.ListOptions{}) {
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, obj.Key)
	}
	want := slices.Sorted(slices.Values(keys))
	if !slices.Equal(got, want) {
		t.Errorf("List returned %q, want %q", got, want)
	}
	// Every object stays inside the objects directory.
	err := filepath.WalkDir(filepath.Dir(b.objects), func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && !strings.HasPrefix(path, b.objects) && path != b.lockPath {
			t.Errorf("found %s outside the objects directory", path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestKeyPathRoundTrip checks every escaped path maps back to its key, and
// that no file name escape can't produce is mistaken for a key.
func TestKeyPathRoundTrip(t *testing.T) {
	for _, key := range []string{"a", "a/b/c", "a/", "/a", "café/日本", "with space", ".hidden/.x", "%2F"} {
		path, err := keyPath(key)
		if err != nil {
			t.Fatalf("keyPath(%q): %v", key, err)
		}
		if got, ok := pathKey(path); !ok || got != key {
			t.Errorf("pathKey(keyPath(%q)) = %q, %t, want %q", key, got, ok, key)
		}
	}
	for _, path := range []string{"A%41", ".tmp", "a~", "a/b", "%4", "%zz", ""} {
		if key, ok := pathKey(path); ok {
			t.Errorf("pathKey(%q) = %q, want no key", path, key)
		}
	}
}

// TestInvalidKeys checks keys that can't be stored are rejected.
func TestInvalidKeys(t *testing.T) {
	b := newBucket(t)
	for _, key := range []string{"", strings.Repeat("é", 100)} {
		if _, err := storage.PutBytes(t.Context(), b, key, []byte("x"), storage.PutOptions{}); !errors.Is(err, errInvalidKey) {
			t.Errorf("Put(%q) returned %v, want an invalid key error", key, err)
		}
	}
}

// TestDeleteRemovesEmptyDirectories checks deleting a directory's last
// object removes the directory, so deleted keys leave nothing behind.
func TestDeleteRemovesEmptyDirectories(t *testing.T) {
	b := newBucket(t)
	if _, err := storage.PutBytes(t.Context(), b, "a/b/c", []byte("x"), storage.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := b.Delete(t.Context(), "a/b/c", storage.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(b.objects)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("objects directory holds %d entries after deleting its only object, want 0", len(entries))
	}
}

// TestMissingBucket checks List reports a removed directory as a missing
// bucket.
func TestMissingBucket(t *testing.T) {
	b := newBucket(t)
	if err := os.RemoveAll(filepath.Dir(b.objects)); err != nil {
		t.Fatal(err)
	}
	if _, err := b.List(t.Context(), storage.ListOptions{}); !errors.Is(err, storage.ErrBucketNotFound) {
		t.Errorf("List of a removed bucket returned %v, want ErrBucketNotFound", err)
	}
}
