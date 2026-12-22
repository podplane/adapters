// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package googlecloudstorage_test

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"errors"
	"os"
	"testing"

	gcs "cloud.google.com/go/storage"

	"github.com/podplane/adapters/internal/e2e"
	"github.com/podplane/adapters/storage"
	"github.com/podplane/adapters/storage/googlecloudstorage"
	"github.com/podplane/adapters/storage/storagetest"
)

// TestFloci runs the storage conformance tests against Floci's Google Cloud
// emulator, through the client library's emulator support.
func TestFloci(t *testing.T) {
	e2e.Require(t)
	t.Setenv("STORAGE_EMULATOR_HOST", "http://"+e2e.FlociGoogle(t))

	const bucket = "adapters-e2e"
	b, err := googlecloudstorage.New(t.Context(), googlecloudstorage.Config{Bucket: bucket})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	client, err := gcs.NewClient(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	if err := client.Bucket(bucket).Create(t.Context(), e2e.GoogleProject, nil); err != nil {
		t.Fatalf("creating bucket: %v", err)
	}

	storagetest.Run(t, b)
	t.Run("JSONReads", func(t *testing.T) { testJSONReads(t, client, bucket) })
	t.Run("GzipEncoded", func(t *testing.T) { testGzipEncoded(t, client, b, bucket, false) })
	t.Run("MissingBucket", func(t *testing.T) {
		missing := googlecloudstorage.NewFromClient(client, googlecloudstorage.Config{Bucket: "missing"})
		if _, err := missing.List(t.Context(), storage.ListOptions{}); !errors.Is(err, storage.ErrBucketNotFound) {
			t.Errorf("List of a missing bucket returned %v, want ErrBucketNotFound", err)
		}
		if _, err := storage.PutBytes(t.Context(), missing, "key", []byte("x"), storage.PutOptions{}); !errors.Is(err, storage.ErrBucketNotFound) {
			t.Errorf("Put to a missing bucket returned %v, want ErrBucketNotFound", err)
		}
	})
}

// TestGoogle runs the storage conformance tests against a real bucket named
// by ADAPTERS_E2E_GOOGLE_BUCKET, using Application Default Credentials.
// They leave objects under storagetest/ for a lifecycle rule to expire.
func TestGoogle(t *testing.T) {
	e2e.Require(t)
	bucket := os.Getenv("ADAPTERS_E2E_GOOGLE_BUCKET")
	if bucket == "" {
		t.Skip("set ADAPTERS_E2E_GOOGLE_BUCKET to run against Google Cloud Storage")
	}
	b, err := googlecloudstorage.New(t.Context(), googlecloudstorage.Config{Bucket: bucket})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	client, err := gcs.NewClient(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	storagetest.Run(t, b)
	if storage.Supports(b, storage.FeatureDeleteBatch) {
		t.Error("Supports reports batch deletes, which the adapter doesn't implement")
	}
	t.Run("JSONReads", func(t *testing.T) { testJSONReads(t, client, bucket) })
	// Floci doesn't transcode, so only real Cloud Storage checks the
	// object it decompresses even when asked not to.
	t.Run("GzipEncoded", func(t *testing.T) { testGzipEncoded(t, client, b, bucket, true) })
}

// testJSONReads runs the conformance tests through a client that reads with
// the JSON API, which rejects ReadCompressed, and checks Get refuses a
// gzip-encoded object it could only read decompressed.
func testJSONReads(t *testing.T, client *gcs.Client, bucket string) {
	jsonClient, err := gcs.NewClient(t.Context(), gcs.WithJSONReads())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = jsonClient.Close() })
	jsonBucket := googlecloudstorage.NewFromClient(jsonClient, googlecloudstorage.Config{Bucket: bucket})
	storagetest.Run(t, jsonBucket)

	key := "storagetest/json-reads/" + rand.Text()
	writeGzip(t, client, bucket, key, "text/plain")
	if r, _, err := jsonBucket.Get(t.Context(), key, storage.GetOptions{}); err == nil {
		_ = r.Close()
		t.Error("Get of a gzip-encoded object through JSON reads succeeded, want an error")
	}
}

// testGzipEncoded checks Get returns a gzip-encoded object's stored bytes,
// with Head's size. With doubleGzip, it also checks Get refuses an object
// whose content type is gzip too, which Cloud Storage always decompresses.
func testGzipEncoded(t *testing.T, client *gcs.Client, b *googlecloudstorage.Bucket, bucket string, doubleGzip bool) {
	key := "storagetest/gzip/" + rand.Text()
	stored := writeGzip(t, client, bucket, key, "text/plain")
	data, info, err := storage.ReadAll(t.Context(), b, key)
	if err != nil {
		t.Fatalf("Get of a gzip-encoded object: %v", err)
	}
	head, err := b.Head(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, stored) || info.Size != head.Size || info.Size != int64(len(stored)) {
		t.Errorf("Get read %d bytes with size %d, want the %d stored bytes and Head's size %d", len(data), info.Size, len(stored), head.Size)
	}
	if !doubleGzip {
		return
	}
	key = "storagetest/gzip/" + rand.Text()
	writeGzip(t, client, bucket, key, "application/gzip")
	if r, _, err := b.Get(t.Context(), key, storage.GetOptions{}); err == nil {
		_ = r.Close()
		t.Error("Get of a doubly gzipped object succeeded, want an error")
	}
}

// writeGzip stores "hello" gzip-compressed at key with Content-Encoding
// gzip and contentType, and returns the stored bytes.
func writeGzip(t *testing.T, client *gcs.Client, bucket, key, contentType string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write([]byte("hello"))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	w := client.Bucket(bucket).Object(key).NewWriter(t.Context())
	w.ContentEncoding = "gzip"
	w.ContentType = contentType
	if _, err := w.Write(buf.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
