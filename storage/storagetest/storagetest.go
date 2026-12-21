// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package storagetest

import (
	"bytes"
	"crypto/rand"
	"errors"
	"io"
	"maps"
	"slices"
	"sync"
	"testing"

	"github.com/podplane/adapters/storage"
)

// Run checks b against the storage.Bucket contract. Every test writes under
// its own random key prefix and leaves its objects behind, so b can be a
// shared bucket, and Run can be called more than once against it.
func Run(t *testing.T, b storage.Bucket) {
	t.Helper()
	tests := []struct {
		name string
		test func(t *testing.T, b storage.Bucket, prefix string)
	}{
		{"PutGetHead", testPutGetHead},
		{"EmptyObject", testEmptyObject},
		{"LargeObject", testLargeObject},
		{"UnknownSize", testUnknownSize},
		{"LargeUnknownSize", testLargeUnknownSize},
		{"Metadata", testMetadata},
		{"UnusualKeys", testUnusualKeys},
		{"NotFound", testNotFound},
		{"Range", testRange},
		{"IfNotExist", testIfNotExist},
		{"IfMatch", testIfMatch},
		{"QuotedVersion", testQuotedVersion},
		{"ConflictingConditions", testConflictingConditions},
		{"ConcurrentIfMatch", testConcurrentIfMatch},
		{"ConcurrentIfNotExist", testConcurrentIfNotExist},
		{"Delete", testDelete},
		{"DeleteIfMatch", testDeleteIfMatch},
		{"List", testList},
		{"ListDelimiter", testListDelimiter},
		{"ListPages", testListPages},
		{"Copy", testCopy},
		{"DeleteBatch", testDeleteBatch},
		{"CheckConditionalWrites", testCheckConditionalWrites},
	}
	run := rand.Text()[:8]
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.test(t, b, "storagetest/"+run+"/"+tc.name+"/")
		})
	}
}

// testPutGetHead checks Put, Get and Head agree on an object's details, and
// that a rewrite changes its version.
func testPutGetHead(t *testing.T, b storage.Bucket, prefix string) {
	key := prefix + "object"
	put, err := storage.PutBytes(t.Context(), b, key, []byte("hello"), storage.PutOptions{ContentType: "text/plain"})
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	if put.Key != key || put.Size != 5 || put.Version == "" {
		t.Errorf("Put returned %+v, want key %s, size 5 and a version", put, key)
	}

	data, got, err := storage.ReadAll(t.Context(), b, key)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if string(data) != "hello" {
		t.Errorf("Get read %q, want %q", data, "hello")
	}
	if got.Key != key || got.Size != 5 || got.Version != put.Version || got.ContentType != "text/plain" || got.LastModified.IsZero() {
		t.Errorf("Get returned %+v, want key %s, size 5, version %s, content type text/plain and a modification time", got, key, put.Version)
	}

	head, err := b.Head(t.Context(), key)
	if err != nil {
		t.Fatalf("Head: %v", err)
	}
	if head.Key != key || head.Size != 5 || head.Version != put.Version || head.ContentType != "text/plain" || head.LastModified.IsZero() {
		t.Errorf("Head returned %+v, want key %s, size 5, version %s, content type text/plain and a modification time", head, key, put.Version)
	}

	again := mustPut(t, b, key, "hello again")
	if again.Version == put.Version {
		t.Errorf("rewriting %s kept version %s, want a new version", key, put.Version)
	}
}

// testEmptyObject checks a zero-byte object round-trips.
func testEmptyObject(t *testing.T, b storage.Bucket, prefix string) {
	key := prefix + "empty"
	mustPut(t, b, key, "")
	data, info, err := storage.ReadAll(t.Context(), b, key)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if len(data) != 0 || info.Size != 0 {
		t.Errorf("Get read %d bytes with size %d, want an empty object", len(data), info.Size)
	}
}

// testLargeObject checks an object larger than S3's multipart threshold
// round-trips.
func testLargeObject(t *testing.T, b storage.Bucket, prefix string) {
	key := prefix + "large"
	want := make([]byte, 6<<20+7) // Over S3's 5 MiB multipart threshold.
	_, _ = rand.Read(want)
	if _, err := storage.PutBytes(t.Context(), b, key, want, storage.PutOptions{}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	got, info, err := storage.ReadAll(t.Context(), b, key)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !bytes.Equal(got, want) || info.Size != int64(len(want)) {
		t.Errorf("Get read %d bytes with size %d, want the %d bytes written", len(got), info.Size, len(want))
	}
}

// testUnknownSize checks Put reads a body of unknown size to its end, and
// reports how much it wrote.
func testUnknownSize(t *testing.T, b storage.Bucket, prefix string) {
	for _, want := range []string{"", "hello"} {
		key := prefix + "object-" + string(rune('0'+len(want)))
		info, err := b.Put(t.Context(), key, unseekable(want), -1, storage.PutOptions{})
		if err != nil {
			t.Fatalf("Put(%q) of unknown size: %v", want, err)
		}
		if info.Size != int64(len(want)) {
			t.Errorf("Put of %d bytes of unknown size returned size %d", len(want), info.Size)
		}
		if got := mustRead(t, b, key); got != want {
			t.Errorf("Get read %q, want %q", got, want)
		}
		if head := mustHead(t, b, key); head.Size != int64(len(want)) || head.Version != info.Version {
			t.Errorf("Head returned %+v, want size %d and version %s", head, len(want), info.Version)
		}
	}
	if _, err := b.Put(t.Context(), prefix+"invalid", unseekable("x"), -2, storage.PutOptions{}); err == nil {
		t.Error("Put with size -2 succeeded, want an error")
	}
}

// testLargeUnknownSize checks a body of unknown size larger than awss3's
// 16 MiB part size, which it writes as a multipart upload, round-trips and
// honours conditions.
func testLargeUnknownSize(t *testing.T, b storage.Bucket, prefix string) {
	key := prefix + "large"
	data := make([]byte, 17<<20+3)
	_, _ = rand.Read(data)
	// Change the data on every write, because S3 versions hash it.
	writes := byte(0)
	put := func(opts storage.PutOptions) (storage.ObjectInfo, error) {
		writes++
		data[0] = writes
		return b.Put(t.Context(), key, io.MultiReader(bytes.NewReader(data)), -1, opts)
	}

	first, err := put(storage.PutOptions{IfNotExist: true})
	if err != nil {
		t.Fatalf("creating %s: %v", key, err)
	}
	if first.Size != int64(len(data)) || first.Version == "" {
		t.Errorf("Put returned %+v, want size %d and a version", first, len(data))
	}
	want := bytes.Clone(data)
	got, info, err := storage.ReadAll(t.Context(), b, key)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !bytes.Equal(got, want) || info.Version != first.Version {
		t.Errorf("Get read %d bytes with version %s, want the %d bytes written with version %s", len(got), info.Version, len(want), first.Version)
	}
	if _, err := put(storage.PutOptions{IfNotExist: true}); !errors.Is(err, storage.ErrPreconditionFailed) {
		t.Errorf("creating %s again returned %v, want ErrPreconditionFailed", key, err)
	}
	second, err := put(storage.PutOptions{IfMatch: first.Version})
	if err != nil {
		t.Fatalf("writing %s with its current version: %v", key, err)
	}
	if _, err := put(storage.PutOptions{IfMatch: first.Version}); !errors.Is(err, storage.ErrPreconditionFailed) {
		t.Errorf("writing %s with a stale version returned %v, want ErrPreconditionFailed", key, err)
	}
	if head := mustHead(t, b, key); head.Version != second.Version {
		t.Errorf("Head returned version %s after failed writes, want %s", head.Version, second.Version)
	}
}

// testMetadata checks custom metadata is stored, reported only where the
// contract says, copied, replaced by a rewrite, and validated.
func testMetadata(t *testing.T, b storage.Bucket, prefix string) {
	key, dst := prefix+"object", prefix+"copy"
	md := map[string]string{"podplane-seed": "complete", "a-1": "Mixed Case: ~!"}
	put, err := storage.PutBytes(t.Context(), b, key, []byte("x"), storage.PutOptions{Metadata: md})
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	if !maps.Equal(put.Metadata, md) {
		t.Errorf("Put returned metadata %v, want %v", put.Metadata, md)
	}
	if head := mustHead(t, b, key); !maps.Equal(head.Metadata, md) {
		t.Errorf("Head returned metadata %v, want %v", head.Metadata, md)
	}
	if _, info, err := storage.ReadAll(t.Context(), b, key); err != nil || info.Metadata != nil {
		t.Errorf("Get returned metadata %v, %v, want none: only Head, Put and Copy report it", info.Metadata, err)
	}
	page, err := b.List(t.Context(), storage.ListOptions{Prefix: key})
	if err != nil || len(page.Objects) != 1 || page.Objects[0].Metadata != nil {
		t.Errorf("List returned %+v, %v, want one object without metadata", page.Objects, err)
	}

	copied, err := storage.Copy(t.Context(), b, dst, key, storage.CopyOptions{})
	if err != nil {
		t.Fatalf("Copy: %v", err)
	}
	if head := mustHead(t, b, dst); !maps.Equal(copied.Metadata, md) || !maps.Equal(head.Metadata, md) {
		t.Errorf("Copy returned metadata %v and stored %v, want %v", copied.Metadata, head.Metadata, md)
	}

	mustPut(t, b, key, "rewritten")
	if head := mustHead(t, b, key); len(head.Metadata) != 0 {
		t.Errorf("rewriting without metadata left %v, want none", head.Metadata)
	}

	invalid := prefix + "invalid"
	if _, err := storage.PutBytes(t.Context(), b, invalid, []byte("x"), storage.PutOptions{Metadata: map[string]string{"Upper": "x"}}); !errors.Is(err, storage.ErrInvalidMetadata) {
		t.Errorf("Put with an uppercase metadata key returned %v, want ErrInvalidMetadata", err)
	}
	if _, err := b.Head(t.Context(), invalid); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("Head after a rejected write returned %v, want ErrNotFound", err)
	}
}

// testUnusualKeys checks keys with spaces, escapes, Unicode and URL syntax
// round-trip and list correctly.
func testUnusualKeys(t *testing.T, b storage.Bucket, prefix string) {
	keys := []string{
		prefix + "with space/and+plus",
		prefix + "percent%2Fslash",
		prefix + "unicode/café-ß-日本",
		prefix + "query?and#hash&amp=1",
	}
	for _, key := range keys {
		mustPut(t, b, key, key)
		if data := mustRead(t, b, key); data != key {
			t.Errorf("Get(%q) read %q, want %q", key, data, key)
		}
	}
	if got := listKeys(t, b, storage.ListOptions{Prefix: prefix}); !slices.Equal(got, sorted(keys)) {
		t.Errorf("List returned %q, want %q", got, sorted(keys))
	}
}

// testNotFound checks Get, Head and Copy of a missing object return
// ErrNotFound.
func testNotFound(t *testing.T, b storage.Bucket, prefix string) {
	key := prefix + "missing"
	if _, _, err := b.Get(t.Context(), key, storage.GetOptions{}); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("Get of a missing object returned %v, want ErrNotFound", err)
	}
	if _, err := b.Head(t.Context(), key); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("Head of a missing object returned %v, want ErrNotFound", err)
	}
	if _, err := storage.Copy(t.Context(), b, prefix+"dst", key, storage.CopyOptions{}); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("Copy of a missing object returned %v, want ErrNotFound", err)
	}
}

// testRange checks ranged reads, including one past the end.
func testRange(t *testing.T, b storage.Bucket, prefix string) {
	key := prefix + "digits"
	mustPut(t, b, key, "0123456789")
	tests := []struct {
		offset, length int64
		want           string
	}{
		{0, 0, "0123456789"},
		{2, 3, "234"},
		{7, 0, "789"},
		{8, 10, "89"},
		{9, 1, "9"},
	}
	for _, tc := range tests {
		r, info, err := b.Get(t.Context(), key, storage.GetOptions{Offset: tc.offset, Length: tc.length})
		if err != nil {
			t.Errorf("Get(offset %d, length %d): %v", tc.offset, tc.length, err)
			continue
		}
		var got bytes.Buffer
		_, err = got.ReadFrom(r)
		_ = r.Close()
		if err != nil {
			t.Errorf("reading offset %d, length %d: %v", tc.offset, tc.length, err)
		}
		if got.String() != tc.want || info.Size != 10 {
			t.Errorf("Get(offset %d, length %d) read %q with size %d, want %q with the whole object's size 10", tc.offset, tc.length, got.String(), info.Size, tc.want)
		}
	}
	if _, _, err := b.Get(t.Context(), key, storage.GetOptions{Offset: 10}); !errors.Is(err, storage.ErrInvalidRange) {
		t.Errorf("Get at offset 10 of a 10-byte object returned %v, want ErrInvalidRange", err)
	}
}

// testIfNotExist checks IfNotExist creates once and leaves the object alone
// after that.
func testIfNotExist(t *testing.T, b storage.Bucket, prefix string) {
	key := prefix + "object"
	if _, err := storage.PutBytes(t.Context(), b, key, []byte("first"), storage.PutOptions{IfNotExist: true}); err != nil {
		t.Fatalf("creating %s: %v", key, err)
	}
	if _, err := storage.PutBytes(t.Context(), b, key, []byte("second"), storage.PutOptions{IfNotExist: true}); !errors.Is(err, storage.ErrPreconditionFailed) {
		t.Errorf("creating %s again returned %v, want ErrPreconditionFailed", key, err)
	}
	if data := mustRead(t, b, key); data != "first" {
		t.Errorf("%s holds %q after a failed create, want %q", key, data, "first")
	}
}

// testIfMatch checks IfMatch writes with the current version and fails with
// a stale one or for a missing object.
func testIfMatch(t *testing.T, b storage.Bucket, prefix string) {
	key := prefix + "object"
	first := mustPut(t, b, key, "first")
	second, err := storage.PutBytes(t.Context(), b, key, []byte("second"), storage.PutOptions{IfMatch: first.Version})
	if err != nil {
		t.Fatalf("writing %s with its current version: %v", key, err)
	}
	if second.Version == first.Version || second.Version == "" {
		t.Errorf("conditional write returned version %q, want a new version", second.Version)
	}
	if head := mustHead(t, b, key); head.Version != second.Version {
		t.Errorf("Head returned version %s, want the %s Put returned", head.Version, second.Version)
	}

	if _, err := storage.PutBytes(t.Context(), b, key, []byte("stale"), storage.PutOptions{IfMatch: first.Version}); !errors.Is(err, storage.ErrPreconditionFailed) {
		t.Errorf("writing %s with a stale version returned %v, want ErrPreconditionFailed", key, err)
	}
	if data := mustRead(t, b, key); data != "second" {
		t.Errorf("%s holds %q after a failed write, want %q", key, data, "second")
	}

	missing := prefix + "missing"
	if _, err := storage.PutBytes(t.Context(), b, missing, []byte("x"), storage.PutOptions{IfMatch: first.Version}); !errors.Is(err, storage.ErrPreconditionFailed) {
		t.Errorf("writing missing %s with IfMatch returned %v, want ErrPreconditionFailed", missing, err)
	}
	if _, err := b.Head(t.Context(), missing); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("Head of %s after a failed write returned %v, want ErrNotFound", missing, err)
	}
}

// testQuotedVersion checks a version quoted by storage.ETag works as a
// condition, as it does when it comes back from an HTTP client.
func testQuotedVersion(t *testing.T, b storage.Bucket, prefix string) {
	key := prefix + "object"
	v := storage.Version(storage.ETag(mustPut(t, b, key, "first").Version))
	next, err := storage.PutBytes(t.Context(), b, key, []byte("second"), storage.PutOptions{IfMatch: v})
	if err != nil {
		t.Fatalf("writing with quoted version %s: %v", v, err)
	}
	if _, err := storage.PutBytes(t.Context(), b, key, []byte("stale"), storage.PutOptions{IfMatch: v}); !errors.Is(err, storage.ErrPreconditionFailed) {
		t.Errorf("writing with a stale quoted version returned %v, want ErrPreconditionFailed", err)
	}
	if err := b.Delete(t.Context(), key, storage.DeleteOptions{IfMatch: storage.Version(storage.ETag(next.Version))}); err != nil {
		t.Errorf("deleting with a quoted version: %v", err)
	}
}

// testConflictingConditions checks Put rejects IfMatch and IfNotExist
// together.
func testConflictingConditions(t *testing.T, b storage.Bucket, prefix string) {
	key := prefix + "object"
	v := mustPut(t, b, key, "x").Version
	if _, err := storage.PutBytes(t.Context(), b, key, []byte("y"), storage.PutOptions{IfMatch: v, IfNotExist: true}); err == nil {
		t.Error("Put with both IfMatch and IfNotExist succeeded, want an error")
	}
}

// testConcurrentIfMatch checks exactly one of several racing writes with
// the same version wins.
func testConcurrentIfMatch(t *testing.T, b storage.Bucket, prefix string) {
	key := prefix + "object"
	v := mustPut(t, b, key, "start").Version
	wins := race(t, func(i int) error {
		_, err := storage.PutBytes(t.Context(), b, key, []byte{byte('a' + i)}, storage.PutOptions{IfMatch: v})
		return err
	})
	if wins != 1 {
		t.Errorf("%d concurrent writes with the same version succeeded, want exactly 1", wins)
	}
}

// testConcurrentIfNotExist checks exactly one of several racing creates wins.
func testConcurrentIfNotExist(t *testing.T, b storage.Bucket, prefix string) {
	key := prefix + "object"
	wins := race(t, func(i int) error {
		_, err := storage.PutBytes(t.Context(), b, key, []byte{byte('a' + i)}, storage.PutOptions{IfNotExist: true})
		return err
	})
	if wins != 1 {
		t.Errorf("%d concurrent creates of one object succeeded, want exactly 1", wins)
	}
}

// race runs write from several goroutines at once, and returns how many
// succeeded. It fails the test if any failed other than by losing.
func race(t *testing.T, write func(i int) error) (wins int) {
	t.Helper()
	const writers = 8
	errs := make([]error, writers)
	var start, done sync.WaitGroup
	start.Add(1)
	for i := range writers {
		done.Go(func() {
			start.Wait()
			errs[i] = write(i)
		})
	}
	start.Done()
	done.Wait()
	for _, err := range errs {
		switch {
		case err == nil:
			wins++
		case !errors.Is(err, storage.ErrPreconditionFailed) && !errors.Is(err, storage.ErrConflict):
			t.Errorf("a losing write returned %v, want ErrPreconditionFailed or ErrConflict", err)
		}
	}
	return wins
}

// testDelete checks Delete removes an object, and succeeds for a missing one.
func testDelete(t *testing.T, b storage.Bucket, prefix string) {
	key := prefix + "object"
	mustPut(t, b, key, "x")
	if err := b.Delete(t.Context(), key, storage.DeleteOptions{}); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := b.Head(t.Context(), key); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("Head after Delete returned %v, want ErrNotFound", err)
	}
	if err := b.Delete(t.Context(), key, storage.DeleteOptions{}); err != nil {
		t.Errorf("deleting a missing object returned %v, want nil", err)
	}
}

// testDeleteIfMatch checks a conditional delete needs the current version
// and an existing object.
func testDeleteIfMatch(t *testing.T, b storage.Bucket, prefix string) {
	key := prefix + "object"
	first := mustPut(t, b, key, "first")
	second := mustPut(t, b, key, "second")
	if err := b.Delete(t.Context(), key, storage.DeleteOptions{IfMatch: first.Version}); !errors.Is(err, storage.ErrPreconditionFailed) {
		t.Errorf("deleting with a stale version returned %v, want ErrPreconditionFailed", err)
	}
	if data := mustRead(t, b, key); data != "second" {
		t.Errorf("%s holds %q after a failed delete, want %q", key, data, "second")
	}
	if err := b.Delete(t.Context(), key, storage.DeleteOptions{IfMatch: second.Version}); err != nil {
		t.Fatalf("deleting with the current version: %v", err)
	}
	if _, err := b.Head(t.Context(), key); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("Head after a conditional delete returned %v, want ErrNotFound", err)
	}
	if err := b.Delete(t.Context(), key, storage.DeleteOptions{IfMatch: second.Version}); !errors.Is(err, storage.ErrPreconditionFailed) {
		t.Errorf("conditionally deleting a missing object returned %v, want ErrPreconditionFailed", err)
	}
}

// testList checks List returns every key under a prefix, with its details,
// on one page.
func testList(t *testing.T, b storage.Bucket, prefix string) {
	want := map[string]storage.ObjectInfo{}
	for _, key := range []string{"a/1", "a/2", "a/b/3", "ab", "b/4"} {
		info := mustPut(t, b, prefix+key, key)
		want[info.Key] = info
	}
	page, err := b.List(t.Context(), storage.ListOptions{Prefix: prefix + "a/"})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	var keys []string
	for _, obj := range page.Objects {
		keys = append(keys, obj.Key)
		w := want[obj.Key]
		if obj.Size != w.Size || obj.Version != w.Version || obj.LastModified.IsZero() {
			t.Errorf("List returned %+v for %s, want size %d, version %s and a modification time", obj, obj.Key, w.Size, w.Version)
		}
	}
	if wantKeys := []string{prefix + "a/1", prefix + "a/2", prefix + "a/b/3"}; !slices.Equal(keys, wantKeys) || page.NextPageToken != "" {
		t.Errorf("List returned keys %q and page token %q, want %q on one page", keys, page.NextPageToken, wantKeys)
	}
}

// testListDelimiter checks a delimiter groups keys into prefixes, including
// when paging one result at a time.
func testListDelimiter(t *testing.T, b storage.Bucket, prefix string) {
	for _, key := range []string{"a/1", "a/b/2", "b/3", "c", "d/4", "e"} {
		mustPut(t, b, prefix+key, key)
	}
	page, err := b.List(t.Context(), storage.ListOptions{Prefix: prefix, Delimiter: "/"})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	wantKeys := []string{prefix + "c", prefix + "e"}
	wantPrefixes := []string{prefix + "a/", prefix + "b/", prefix + "d/"}
	if keys := infoKeys(page.Objects); !slices.Equal(keys, wantKeys) || !slices.Equal(page.Prefixes, wantPrefixes) {
		t.Errorf("List returned keys %q and prefixes %q, want %q and %q", keys, page.Prefixes, wantKeys, wantPrefixes)
	}

	// Paging one result at a time must still visit each once.
	var keys, prefixes []string
	opts := storage.ListOptions{Prefix: prefix, Delimiter: "/", Limit: 1}
	for range 20 {
		page, err := b.List(t.Context(), opts)
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		keys = append(keys, infoKeys(page.Objects)...)
		prefixes = append(prefixes, page.Prefixes...)
		if page.NextPageToken == "" {
			break
		}
		opts.PageToken = page.NextPageToken
	}
	if !slices.Equal(keys, wantKeys) || !slices.Equal(prefixes, wantPrefixes) {
		t.Errorf("paging one result at a time returned keys %q and prefixes %q, want %q and %q", keys, prefixes, wantKeys, wantPrefixes)
	}
}

// testListPages checks Limit splits a listing into pages that together
// return every key once.
func testListPages(t *testing.T, b storage.Bucket, prefix string) {
	var want []string
	for _, key := range []string{"1", "2", "3", "4", "5", "6", "7"} {
		mustPut(t, b, prefix+key, key)
		want = append(want, prefix+key)
	}
	var pages int
	var got []string
	opts := storage.ListOptions{Prefix: prefix, Limit: 3}
	for {
		page, err := b.List(t.Context(), opts)
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		pages++
		if len(page.Objects) > 3 {
			t.Errorf("List returned %d objects, want at most the limit of 3", len(page.Objects))
		}
		got = append(got, infoKeys(page.Objects)...)
		if page.NextPageToken == "" || pages > len(want) {
			break
		}
		opts.PageToken = page.NextPageToken
	}
	if !slices.Equal(got, want) || pages < 3 {
		t.Errorf("listing 3 at a time returned %q over %d pages, want %q over at least 3", got, pages, want)
	}
	if got := listKeys(t, b, storage.ListOptions{Prefix: prefix, Limit: 2}); !slices.Equal(got, want) {
		t.Errorf("Objects returned %q, want %q", got, want)
	}
}

// testCopy checks Copy duplicates data and content type, and honours the
// destination's conditions.
func testCopy(t *testing.T, b storage.Bucket, prefix string) {
	src, dst := prefix+"src", prefix+"dst"
	if _, err := storage.PutBytes(t.Context(), b, src, []byte("copied"), storage.PutOptions{ContentType: "text/plain"}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	copied, err := storage.Copy(t.Context(), b, dst, src, storage.CopyOptions{IfNotExist: true})
	if err != nil {
		t.Fatalf("Copy: %v", err)
	}
	if copied.Key != dst || copied.Size != 6 || copied.Version == "" {
		t.Errorf("Copy returned %+v, want key %s, size 6 and a version", copied, dst)
	}
	data, info, err := storage.ReadAll(t.Context(), b, dst)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if string(data) != "copied" || info.ContentType != "text/plain" || info.Version != copied.Version {
		t.Errorf("copy holds %q with %+v, want %q, content type text/plain and version %s", data, info, "copied", copied.Version)
	}
	if _, err := storage.Copy(t.Context(), b, dst, src, storage.CopyOptions{IfNotExist: true}); !errors.Is(err, storage.ErrPreconditionFailed) {
		t.Errorf("copying over an existing object with IfNotExist returned %v, want ErrPreconditionFailed", err)
	}
	if _, err := storage.Copy(t.Context(), b, dst, src, storage.CopyOptions{IfMatch: copied.Version}); err != nil {
		t.Errorf("copying with the destination's version: %v", err)
	}

	stale := mustPut(t, b, dst, "overwritten").Version
	mustPut(t, b, dst, "overwritten again")
	if _, err := storage.Copy(t.Context(), b, dst, src, storage.CopyOptions{IfMatch: stale}); !errors.Is(err, storage.ErrPreconditionFailed) {
		t.Errorf("copying with a stale destination version returned %v, want ErrPreconditionFailed", err)
	}
}

// testDeleteBatch checks DeleteBatch removes every key, ignoring missing ones.
func testDeleteBatch(t *testing.T, b storage.Bucket, prefix string) {
	var keys []string
	for _, key := range []string{"1", "2", "3"} {
		mustPut(t, b, prefix+key, key)
		keys = append(keys, prefix+key)
	}
	keys = append(keys, prefix+"missing")
	if err := storage.DeleteBatch(t.Context(), b, keys); err != nil {
		t.Fatalf("DeleteBatch: %v", err)
	}
	if got := listKeys(t, b, storage.ListOptions{Prefix: prefix}); len(got) != 0 {
		t.Errorf("objects %q remain after DeleteBatch", got)
	}
}

// testCheckConditionalWrites checks the bucket passes the probe, both when
// it creates the probe and when it reuses it.
func testCheckConditionalWrites(t *testing.T, b storage.Bucket, prefix string) {
	for range 2 { // Once to create the probe, once to reuse it.
		if err := storage.CheckConditionalWrites(t.Context(), b, prefix+"probe"); err != nil {
			t.Fatalf("CheckConditionalWrites: %v", err)
		}
	}
}

// unseekable returns a reader for s that hides io.Seeker, as a network
// stream would.
func unseekable(s string) io.Reader {
	return io.MultiReader(bytes.NewReader([]byte(s)))
}

// mustPut writes an object.
func mustPut(t *testing.T, b storage.Bucket, key, data string) storage.ObjectInfo {
	t.Helper()
	info, err := storage.PutBytes(t.Context(), b, key, []byte(data), storage.PutOptions{})
	if err != nil {
		t.Fatalf("Put(%q): %v", key, err)
	}
	return info
}

// mustRead reads a whole object as a string.
func mustRead(t *testing.T, b storage.Bucket, key string) string {
	t.Helper()
	data, _, err := storage.ReadAll(t.Context(), b, key)
	if err != nil {
		t.Fatalf("Get(%q): %v", key, err)
	}
	return string(data)
}

// mustHead describes an object.
func mustHead(t *testing.T, b storage.Bucket, key string) storage.ObjectInfo {
	t.Helper()
	info, err := b.Head(t.Context(), key)
	if err != nil {
		t.Fatalf("Head(%q): %v", key, err)
	}
	return info
}

// listKeys lists every key matching opts with storage.Objects.
func listKeys(t *testing.T, b storage.Bucket, opts storage.ListOptions) []string {
	t.Helper()
	var keys []string
	for obj, err := range storage.Objects(t.Context(), b, opts) {
		if err != nil {
			t.Fatalf("listing %s: %v", opts.Prefix, err)
		}
		keys = append(keys, obj.Key)
	}
	return keys
}

// infoKeys returns the objects' keys.
func infoKeys(objs []storage.ObjectInfo) []string {
	keys := make([]string, 0, len(objs))
	for _, obj := range objs {
		keys = append(keys, obj.Key)
	}
	return keys
}

// sorted returns a sorted copy of s.
func sorted(s []string) []string {
	s = slices.Clone(s)
	slices.Sort(s)
	return s
}
