// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package googlecloudstorage_test

import (
	"compress/gzip"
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
	t.Run("JSONReads", func(t *testing.T) {
		// The library rejects custom Accept-Encoding headers on JSON reads.
		jsonClient, err := gcs.NewClient(t.Context(), gcs.WithJSONReads())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = jsonClient.Close() })
		jsonBucket := googlecloudstorage.NewFromClient(jsonClient, googlecloudstorage.Config{Bucket: bucket})
		storagetest.Run(t, jsonBucket)

		// JSON reads decompress gzip-encoded objects, so Get must fail
		// rather than return bytes that don't match Head's size.
		w := client.Bucket(bucket).Object("json-reads/gzip").NewWriter(t.Context())
		w.ContentEncoding = "gzip"
		zw := gzip.NewWriter(w)
		_, _ = zw.Write([]byte("hello"))
		if err := errors.Join(zw.Close(), w.Close()); err != nil {
			t.Fatal(err)
		}
		if r, _, err := jsonBucket.Get(t.Context(), "json-reads/gzip", storage.GetOptions{}); err == nil {
			_ = r.Close()
			t.Error("Get of a gzip-encoded object through JSON reads succeeded, want an error")
		}
	})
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
	storagetest.Run(t, b)
	if storage.Supports(b, storage.FeatureDeleteBatch) {
		t.Error("Supports reports batch deletes, which the adapter doesn't implement")
	}
}
