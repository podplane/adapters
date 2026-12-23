// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package storage_test

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/podplane/adapters/storage"
	"github.com/podplane/adapters/storage/memory"
)

// noConditions ignores IfMatch and IfNotExist, like some S3-compatible
// stores.
type noConditions struct{ storage.Bucket }

// Put writes without any conditions.
func (n noConditions) Put(ctx context.Context, key string, body io.Reader, size int64, _ ...storage.PutOption) (storage.ObjectInfo, error) {
	return n.Bucket.Put(ctx, key, body, size)
}

// noIfMatch ignores IfMatch but enforces IfNotExist.
type noIfMatch struct{ storage.Bucket }

// Put writes without IfMatch.
func (n noIfMatch) Put(ctx context.Context, key string, body io.Reader, size int64, opts ...storage.PutOption) (storage.ObjectInfo, error) {
	if storage.NewPutOptions(opts...).IfNotExist {
		return n.Bucket.Put(ctx, key, body, size, storage.IfNotExist())
	}
	return n.Bucket.Put(ctx, key, body, size)
}

// noIfNotExist ignores IfNotExist but enforces IfMatch.
type noIfNotExist struct{ storage.Bucket }

// Put writes without IfNotExist.
func (n noIfNotExist) Put(ctx context.Context, key string, body io.Reader, size int64, opts ...storage.PutOption) (storage.ObjectInfo, error) {
	if v := storage.NewPutOptions(opts...).IfMatch; v != "" {
		return n.Bucket.Put(ctx, key, body, size, storage.IfMatch(v))
	}
	return n.Bucket.Put(ctx, key, body, size)
}

// dropsCreates reports creates as successful without storing anything.
type dropsCreates struct{ storage.Bucket }

// Put discards IfNotExist writes.
func (d dropsCreates) Put(ctx context.Context, key string, body io.Reader, size int64, opts ...storage.PutOption) (storage.ObjectInfo, error) {
	if storage.NewPutOptions(opts...).IfNotExist {
		return storage.ObjectInfo{Key: key, Version: "dropped"}, nil
	}
	return d.Bucket.Put(ctx, key, body, size, opts...)
}

// changesVersions returns versions from Head that its Put doesn't accept,
// like an adapter that alters them.
type changesVersions struct{ storage.Bucket }

// Head returns the object with a changed version.
func (c changesVersions) Head(ctx context.Context, key string) (storage.ObjectInfo, error) {
	info, err := c.Bucket.Head(ctx, key)
	info.Version = "changed-" + info.Version
	return info, err
}

// TestCheckConditionalWrites checks the probe catches buckets that ignore
// either condition or misreport writes.
func TestCheckConditionalWrites(t *testing.T) {
	tests := []struct {
		name   string
		bucket storage.Bucket
		want   string // Part of the error, or "" for none.
	}{
		{"enforced", &memory.Bucket{}, ""},
		{"ignored", noConditions{&memory.Bucket{}}, "stale version"},
		{"If-Match ignored", noIfMatch{&memory.Bucket{}}, "stale version"},
		{"If-None-Match ignored", noIfNotExist{&memory.Bucket{}}, "already exists"},
		{"creates dropped", dropsCreates{&memory.Bucket{}}, "didn't store the object"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := storage.CheckConditionalWrites(t.Context(), tc.bucket, "probe")
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("CheckConditionalWrites: %v", err)
			case tc.want == "":
			case !errors.Is(err, storage.ErrConditionalWritesUnsupported) || !strings.Contains(err.Error(), tc.want):
				t.Fatalf("CheckConditionalWrites returned %v, want ErrConditionalWritesUnsupported mentioning %q", err, tc.want)
			}
		})
	}
}

// TestCheckConditionalWritesReusesProbe checks the probe works when its
// object already exists.
func TestCheckConditionalWritesReusesProbe(t *testing.T) {
	b := &memory.Bucket{}
	if _, err := storage.PutBytes(t.Context(), b, "probe", []byte("existing")); err != nil {
		t.Fatal(err)
	}
	if err := storage.CheckConditionalWrites(t.Context(), b, "probe"); err != nil {
		t.Fatalf("CheckConditionalWrites with an existing probe: %v", err)
	}
}

// TestCheckConditionalWritesChangedVersions checks the probe gives up, and
// doesn't blame the bucket, when Head's versions never match.
func TestCheckConditionalWritesChangedVersions(t *testing.T) {
	err := storage.CheckConditionalWrites(t.Context(), changesVersions{&memory.Bucket{}}, "probe")
	if err == nil || errors.Is(err, storage.ErrConditionalWritesUnsupported) || !strings.Contains(err.Error(), "passes versions through unchanged") {
		t.Fatalf("CheckConditionalWrites returned %v, want an error about changed versions", err)
	}
}

// interferes writes the probe once before the first IfMatch write, as
// another checker could between our Head and Put.
type interferes struct {
	storage.Bucket
	once sync.Once
}

// Put writes the key unconditionally before the first IfMatch write.
func (i *interferes) Put(ctx context.Context, key string, body io.Reader, size int64, opts ...storage.PutOption) (storage.ObjectInfo, error) {
	if storage.NewPutOptions(opts...).IfMatch != "" {
		var err error
		i.once.Do(func() { _, err = storage.PutBytes(ctx, i.Bucket, key, []byte("other checker")) })
		if err != nil {
			return storage.ObjectInfo{}, err
		}
	}
	return i.Bucket.Put(ctx, key, body, size, opts...)
}

// TestCheckConditionalWritesRetries checks the probe reads the object again
// and retries when another writer changes it after Head.
func TestCheckConditionalWritesRetries(t *testing.T) {
	if err := storage.CheckConditionalWrites(t.Context(), &interferes{Bucket: &memory.Bucket{}}, "probe"); err != nil {
		t.Fatalf("CheckConditionalWrites after another write: %v", err)
	}
}

// TestCheckConditionalWritesConcurrent checks several checkers sharing one
// probe all pass.
func TestCheckConditionalWritesConcurrent(t *testing.T) {
	b := &memory.Bucket{}
	const checkers = 8
	errs := make([]error, checkers)
	var wg sync.WaitGroup
	for i := range checkers {
		wg.Go(func() { errs[i] = storage.CheckConditionalWrites(t.Context(), b, "probe") })
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("checker %d: %v", i, err)
		}
	}
}

// errBroken is the error broken returns.
var errBroken = errors.New("broken")

// broken fails its Put calls after the first okPuts, and every Head if
// failHead is set.
type broken struct {
	storage.Bucket
	okPuts   int
	failHead bool
	puts     int
}

// Put fails once okPuts calls have succeeded.
func (b *broken) Put(ctx context.Context, key string, body io.Reader, size int64, opts ...storage.PutOption) (storage.ObjectInfo, error) {
	if b.puts++; b.puts > b.okPuts {
		return storage.ObjectInfo{}, errBroken
	}
	return b.Bucket.Put(ctx, key, body, size, opts...)
}

// Head fails if failHead is set.
func (b *broken) Head(ctx context.Context, key string) (storage.ObjectInfo, error) {
	if b.failHead {
		return storage.ObjectInfo{}, errBroken
	}
	return b.Bucket.Head(ctx, key)
}

// TestCheckConditionalWritesErrors checks the probe returns the bucket's
// own errors, and doesn't report them as unenforced conditions. The probe's
// writes are, in order: the create, the write with the current version, the
// write with a stale version, and the create of the existing object.
func TestCheckConditionalWritesErrors(t *testing.T) {
	tests := []struct {
		name string
		b    *broken
		want string
	}{
		{"Head fails", &broken{failHead: true}, "reading probe"},
		{"create fails", &broken{}, "creating probe"},
		{"current-version write fails", &broken{okPuts: 1}, "with its version"},
		{"stale-version write fails", &broken{okPuts: 2}, "with a stale version"},
		{"create of the existing object fails", &broken{okPuts: 3}, "when it exists"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tc.b.Bucket = &memory.Bucket{}
			err := storage.CheckConditionalWrites(t.Context(), tc.b, "probe")
			if !errors.Is(err, errBroken) || errors.Is(err, storage.ErrConditionalWritesUnsupported) || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("CheckConditionalWrites returned %v, want the bucket's error while %s", err, tc.want)
			}
		})
	}
}
