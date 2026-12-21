// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package coordinationtest

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/podplane/adapters/coordination"
)

// Run checks s against the coordination.Store contract. Every test writes
// under its own random key prefix and deletes the records it creates, so s
// can be a shared store, and Run can be called more than once against it.
func Run(t *testing.T, s coordination.Store) {
	t.Helper()
	tests := []struct {
		name string
		test func(t *testing.T, s coordination.Store, prefix string)
	}{
		{"RoundTrip", testRoundTrip},
		{"Versions", testVersions},
		{"IfNotExist", testIfNotExist},
		{"IfMatch", testIfMatch},
		{"DeleteRecreate", testDeleteRecreate},
		{"ConcurrentIfNotExist", testConcurrentIfNotExist},
		{"ConcurrentIfMatch", testConcurrentIfMatch},
		{"Invalid", testInvalid},
		{"NotFound", testNotFound},
		{"Check", testCheck},
	}
	run := rand.Text()[:8]
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.test(t, s, "coordinationtest/"+run+"/"+tc.name+"/")
		})
	}
}

// testRoundTrip checks binary, empty, maximum-size and Unicode values, and
// keys with "/", Unicode, the maximum length and maximum-length segments,
// come back as written, with the version Put returned.
func testRoundTrip(t *testing.T, s coordination.Store, prefix string) {
	binary := make([]byte, 256)
	for i := range binary {
		binary[i] = byte(i)
	}
	largest := make([]byte, coordination.MaxValueLength)
	_, _ = rand.Read(largest)
	// Segments of the longest length whose every byte a file system bucket
	// must escape, as a directory and as a file.
	widest := strings.Repeat("日", coordination.MaxSegmentLength/len("日")) + strings.Repeat("%", coordination.MaxSegmentLength%len("日"))
	records := []struct {
		key   string
		value []byte
	}{
		{prefix + "binary", binary},
		{prefix + "empty", []byte{}},
		{prefix + "largest", largest},
		{prefix + "unicode/café/日本", []byte("café ß 日本 🦀")},
		{segmentedKey(prefix, coordination.MaxKeyLength), []byte("longest key")},
		{prefix + widest + "/" + widest, []byte("widest segments")},
	}
	for _, r := range records {
		put := mustPut(t, s, r.key, r.value, coordination.PutOptions{})
		if put.Key != r.key || put.Version == "" {
			t.Errorf("Put(%q) returned %+v, want its key and a version", r.key, put)
		}
		got := mustGet(t, s, r.key)
		if got.Key != r.key || !bytes.Equal(got.Value, r.value) || got.Version != put.Version {
			t.Errorf("Get(%q) returned key %q, %d bytes and version %q, want its key, the %d bytes written and version %q", r.key, got.Key, len(got.Value), got.Version, len(r.value), put.Version)
		}
	}
}

// testVersions checks each write with a new value returns a new version,
// which Get then reports.
func testVersions(t *testing.T, s coordination.Store, prefix string) {
	key := prefix + "record"
	seen := map[coordination.Version]bool{}
	for _, value := range []string{"first", "second", "third"} {
		put := mustPut(t, s, key, []byte(value), coordination.PutOptions{})
		if seen[put.Version] {
			t.Errorf("writing %q returned version %q, which an earlier write returned", value, put.Version)
		}
		seen[put.Version] = true
		if got := mustGet(t, s, key); got.Version != put.Version || string(got.Value) != value {
			t.Errorf("Get after writing %q returned %q with version %q, want version %q", value, got.Value, got.Version, put.Version)
		}
	}
}

// testIfNotExist checks IfNotExist creates a record once, and then fails
// without writing.
func testIfNotExist(t *testing.T, s coordination.Store, prefix string) {
	key := prefix + "record"
	first := mustPut(t, s, key, []byte("first"), coordination.PutOptions{IfNotExist: true})
	if _, err := s.Put(t.Context(), key, []byte("second"), coordination.PutOptions{IfNotExist: true}); !errors.Is(err, coordination.ErrPreconditionFailed) {
		t.Errorf("Put with IfNotExist of an existing record returned %v, want ErrPreconditionFailed", err)
	}
	if got := mustGet(t, s, key); string(got.Value) != "first" || got.Version != first.Version {
		t.Errorf("Get after a rejected write returned %q with version %q, want %q with version %q", got.Value, got.Version, "first", first.Version)
	}
}

// testIfMatch checks IfMatch writes with the current version, and fails
// without writing with a stale one or on a missing record.
func testIfMatch(t *testing.T, s coordination.Store, prefix string) {
	key := prefix + "record"
	first := mustPut(t, s, key, []byte("first"), coordination.PutOptions{})
	second := mustPut(t, s, key, []byte("second"), coordination.PutOptions{IfMatch: first.Version})
	if second.Version == first.Version {
		t.Errorf("Put with IfMatch kept version %q, want a new version", first.Version)
	}
	if _, err := s.Put(t.Context(), key, []byte("stale"), coordination.PutOptions{IfMatch: first.Version}); !errors.Is(err, coordination.ErrPreconditionFailed) {
		t.Errorf("Put with a stale version returned %v, want ErrPreconditionFailed", err)
	}
	// Versions are opaque, so one this store never returned just doesn't
	// match.
	if _, err := s.Put(t.Context(), key, []byte("foreign"), coordination.PutOptions{IfMatch: "not-a-version"}); !errors.Is(err, coordination.ErrPreconditionFailed) {
		t.Errorf("Put with a version the store never returned returned %v, want ErrPreconditionFailed", err)
	}
	if got := mustGet(t, s, key); string(got.Value) != "second" || got.Version != second.Version {
		t.Errorf("Get after rejected writes returned %q with version %q, want %q with version %q", got.Value, got.Version, "second", second.Version)
	}

	missing := prefix + "missing"
	if _, err := s.Put(t.Context(), missing, []byte("x"), coordination.PutOptions{IfMatch: second.Version}); !errors.Is(err, coordination.ErrPreconditionFailed) {
		t.Errorf("Put with IfMatch of a missing record returned %v, want ErrPreconditionFailed", err)
	}
	if _, err := s.Get(t.Context(), missing); !errors.Is(err, coordination.ErrNotFound) {
		t.Errorf("Get after a rejected create returned %v, want ErrNotFound", err)
	}
}

// testDeleteRecreate checks Delete removes a record, and that its old
// version doesn't match a new record at the same key.
func testDeleteRecreate(t *testing.T, s coordination.Store, prefix string) {
	key := prefix + "record"
	old := mustPut(t, s, key, []byte("first"), coordination.PutOptions{})
	if err := s.Delete(t.Context(), key); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := s.Get(t.Context(), key); !errors.Is(err, coordination.ErrNotFound) {
		t.Errorf("Get after Delete returned %v, want ErrNotFound", err)
	}
	if _, err := s.Put(t.Context(), key, []byte("stale"), coordination.PutOptions{IfMatch: old.Version}); !errors.Is(err, coordination.ErrPreconditionFailed) {
		t.Errorf("Put with the deleted record's version returned %v, want ErrPreconditionFailed", err)
	}
	// A new value, because on S3 the same value would get the same ETag.
	mustPut(t, s, key, []byte("second"), coordination.PutOptions{IfNotExist: true})
	if _, err := s.Put(t.Context(), key, []byte("stale"), coordination.PutOptions{IfMatch: old.Version}); !errors.Is(err, coordination.ErrPreconditionFailed) {
		t.Errorf("Put to a recreated record with the deleted one's version returned %v, want ErrPreconditionFailed", err)
	}
}

// testConcurrentIfNotExist checks exactly one of several racing creates
// succeeds.
func testConcurrentIfNotExist(t *testing.T, s coordination.Store, prefix string) {
	key := prefix + "record"
	race(t, s, key, coordination.PutOptions{IfNotExist: true})
}

// testConcurrentIfMatch checks exactly one of several racing writes with
// the same version succeeds.
func testConcurrentIfMatch(t *testing.T, s coordination.Store, prefix string) {
	key := prefix + "record"
	v := mustPut(t, s, key, []byte("start"), coordination.PutOptions{}).Version
	race(t, s, key, coordination.PutOptions{IfMatch: v})
}

// race runs concurrent writes to key with opts, each of its own value, and
// checks exactly one succeeds, the rest return ErrPreconditionFailed, and
// Get then returns the winner's value and version.
func race(t *testing.T, s coordination.Store, key string, opts coordination.PutOptions) {
	t.Helper()
	cleanup(t, s, key)
	const writers = 4
	infos := make([]coordination.RecordInfo, writers)
	errs := make([]error, writers)
	var start, done sync.WaitGroup
	start.Add(1)
	for i := range writers {
		done.Go(func() {
			start.Wait()
			infos[i], errs[i] = s.Put(t.Context(), key, []byte{byte('a' + i)}, opts)
		})
	}
	start.Done()
	done.Wait()

	winner := -1
	for i, err := range errs {
		switch {
		case err == nil && winner >= 0:
			t.Errorf("writers %d and %d both succeeded, want exactly one", winner, i)
		case err == nil:
			winner = i
		case !errors.Is(err, coordination.ErrPreconditionFailed):
			t.Errorf("a losing write returned %v, want ErrPreconditionFailed", err)
		}
	}
	if winner < 0 {
		t.Fatal("no write succeeded, want exactly one")
	}
	if got := mustGet(t, s, key); !bytes.Equal(got.Value, []byte{byte('a' + winner)}) || got.Version != infos[winner].Version {
		t.Errorf("Get returned %q with version %q, want the winner's %q with version %q", got.Value, got.Version, []byte{byte('a' + winner)}, infos[winner].Version)
	}
}

// testInvalid checks keys and values outside the portable limits, and
// conflicting conditions, return errors without writing.
func testInvalid(t *testing.T, s coordination.Store, prefix string) {
	key := prefix + "record"
	for _, bad := range []string{
		"",
		segmentedKey(prefix, coordination.MaxKeyLength+1),
		prefix + strings.Repeat("k", coordination.MaxSegmentLength+1) + "/record",
		prefix + "\xff",
	} {
		if _, err := s.Put(t.Context(), bad, []byte("x"), coordination.PutOptions{}); !errors.Is(err, coordination.ErrInvalidKey) {
			if err == nil {
				cleanup(t, s, bad)
			}
			t.Errorf("Put(%q) returned %v, want ErrInvalidKey", bad, err)
		}
		if _, err := s.Get(t.Context(), bad); !errors.Is(err, coordination.ErrInvalidKey) {
			t.Errorf("Get(%q) returned %v, want ErrInvalidKey", bad, err)
		}
		if err := s.Delete(t.Context(), bad); !errors.Is(err, coordination.ErrInvalidKey) {
			t.Errorf("Delete(%q) returned %v, want ErrInvalidKey", bad, err)
		}
	}

	if _, err := s.Put(t.Context(), key, make([]byte, coordination.MaxValueLength+1), coordination.PutOptions{}); !errors.Is(err, coordination.ErrInvalidValue) {
		if err == nil {
			cleanup(t, s, key)
		}
		t.Errorf("Put of a %d-byte value returned %v, want ErrInvalidValue", coordination.MaxValueLength+1, err)
	}
	if _, err := s.Put(t.Context(), key, []byte("x"), coordination.PutOptions{IfMatch: "v", IfNotExist: true}); err == nil {
		cleanup(t, s, key)
		t.Error("Put with both IfMatch and IfNotExist succeeded, want an error")
	}
	if _, err := s.Get(t.Context(), key); !errors.Is(err, coordination.ErrNotFound) {
		t.Errorf("Get after rejected writes returned %v, want ErrNotFound", err)
	}
}

// testNotFound checks Get of a missing record returns ErrNotFound, and
// Delete of one succeeds.
func testNotFound(t *testing.T, s coordination.Store, prefix string) {
	key := prefix + "missing"
	if _, err := s.Get(t.Context(), key); !errors.Is(err, coordination.ErrNotFound) {
		t.Errorf("Get of a missing record returned %v, want ErrNotFound", err)
	}
	if err := s.Delete(t.Context(), key); err != nil {
		t.Errorf("Delete of a missing record returned %v, want nil", err)
	}
}

// testCheck checks the store passes coordination.Check, both when it
// creates the probe and when it reuses it.
func testCheck(t *testing.T, s coordination.Store, prefix string) {
	key := prefix + "probe"
	cleanup(t, s, key)
	for range 2 {
		if err := coordination.Check(t.Context(), s, key); err != nil {
			t.Fatalf("Check: %v", err)
		}
	}
}

// segmentedKey returns a key of n bytes that starts with prefix, made of
// segments of MaxSegmentLength bytes, and a shorter last one.
func segmentedKey(prefix string, n int) string {
	key := []byte(prefix + strings.Repeat("k", n-len(prefix)))
	for i := len(prefix) + coordination.MaxSegmentLength; i < n-1; i += coordination.MaxSegmentLength + 1 {
		key[i] = '/'
	}
	return string(key)
}

// mustPut writes a record, deleting it when t ends.
func mustPut(t *testing.T, s coordination.Store, key string, value []byte, opts coordination.PutOptions) coordination.RecordInfo {
	t.Helper()
	cleanup(t, s, key)
	info, err := s.Put(t.Context(), key, value, opts)
	if err != nil {
		t.Fatalf("Put(%q): %v", key, err)
	}
	return info
}

// mustGet reads a record.
func mustGet(t *testing.T, s coordination.Store, key string) coordination.Record {
	t.Helper()
	r, err := s.Get(t.Context(), key)
	if err != nil {
		t.Fatalf("Get(%q): %v", key, err)
	}
	return r
}

// cleanup deletes key when t ends.
func cleanup(t *testing.T, s coordination.Store, key string) {
	t.Cleanup(func() {
		// t.Context is canceled by the time cleanups run.
		if err := s.Delete(context.Background(), key); err != nil {
			t.Errorf("deleting %q: %v", key, err)
		}
	})
}
