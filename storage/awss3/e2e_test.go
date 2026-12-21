// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package awss3_test

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"

	"github.com/podplane/adapters/coordination"
	"github.com/podplane/adapters/coordination/coordinationtest"
	"github.com/podplane/adapters/internal/e2e"
	"github.com/podplane/adapters/storage"
	"github.com/podplane/adapters/storage/awss3"
	"github.com/podplane/adapters/storage/storagetest"
)

// TestSeaweedFS runs the storage conformance tests against SeaweedFS.
func TestSeaweedFS(t *testing.T) {
	e2e.Require(t)
	endpoint := e2e.SeaweedFS(t)
	client := s3.New(s3.Options{
		Region:       "us-east-1",
		BaseEndpoint: aws.String(endpoint),
		UsePathStyle: true,
		Credentials:  credentials.NewStaticCredentialsProvider(e2e.S3AccessKey, e2e.S3SecretKey, ""),
	})
	e2e.WaitFor(t, time.Minute, func(ctx context.Context) error {
		_, err := client.ListBuckets(ctx, &s3.ListBucketsInput{})
		return err
	})
	const bucket = "adapters-e2e"
	if _, err := client.CreateBucket(t.Context(), &s3.CreateBucketInput{Bucket: aws.String(bucket)}); err != nil {
		t.Fatalf("creating bucket: %v", err)
	}

	b := awss3.NewFromClient(client, awss3.Config{Bucket: bucket})
	storagetest.Run(t, b)
	t.Run("Coordination", func(t *testing.T) { coordinationtest.Run(t, coordination.FromBucket(b)) })
	t.Run("UnseekableBody", func(t *testing.T) { testUnseekableBody(t, b) })
	t.Run("MissingBucket", func(t *testing.T) {
		// A missing bucket is a configuration error, not a missing object.
		missing := awss3.NewFromClient(client, awss3.Config{Bucket: "missing"})
		_, _, err := missing.Get(t.Context(), "key", storage.GetOptions{})
		var apiErr smithy.APIError
		if !errors.Is(err, storage.ErrBucketNotFound) || errors.Is(err, storage.ErrNotFound) || !errors.As(err, &apiErr) {
			t.Errorf("Get from a missing bucket returned %v, want ErrBucketNotFound wrapping the SDK's error", err)
		}
		if _, err := missing.List(t.Context(), storage.ListOptions{}); !errors.Is(err, storage.ErrBucketNotFound) {
			t.Errorf("List of a missing bucket returned %v, want ErrBucketNotFound", err)
		}
	})
	t.Run("New", func(t *testing.T) {
		t.Setenv("AWS_ACCESS_KEY_ID", e2e.S3AccessKey)
		t.Setenv("AWS_SECRET_ACCESS_KEY", e2e.S3SecretKey)
		t.Setenv("AWS_REGION", "")
		t.Setenv("AWS_CONFIG_FILE", os.DevNull)
		b, err := awss3.New(t.Context(), awss3.Config{Bucket: bucket, Endpoint: endpoint, PathStyle: true})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := storage.PutBytes(t.Context(), b, "new/object", []byte("x"), storage.PutOptions{}); err != nil {
			t.Errorf("Put through a Bucket from New: %v", err)
		}
	})
}

// TestAWS runs the storage conformance tests against a real S3 bucket
// named by ADAPTERS_E2E_AWS_S3_BUCKET, using the SDK's default credentials.
// They leave objects under storagetest/ for a lifecycle rule to expire.
func TestAWS(t *testing.T) {
	e2e.Require(t)
	bucket := os.Getenv("ADAPTERS_E2E_AWS_S3_BUCKET")
	if bucket == "" {
		t.Skip("set ADAPTERS_E2E_AWS_S3_BUCKET to run against Amazon S3")
	}
	b, err := awss3.New(t.Context(), awss3.Config{Bucket: bucket})
	if err != nil {
		t.Fatal(err)
	}
	storagetest.Run(t, b)
	t.Run("UnseekableBody", func(t *testing.T) { testUnseekableBody(t, b) })
}

// testUnseekableBody checks Put sends bodies the SDK can't seek, such as
// network streams.
func testUnseekableBody(t *testing.T, b storage.Bucket) {
	key := "unseekable/" + strings.ReplaceAll(t.Name(), "/", "-")
	body := io.MultiReader(strings.NewReader("hello, "), strings.NewReader("world"))
	if _, err := b.Put(t.Context(), key, body, 12, storage.PutOptions{IfNotExist: true}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	data, _, err := storage.ReadAll(t.Context(), b, key)
	if err != nil || string(data) != "hello, world" {
		t.Errorf("Get returned %q, %v, want %q", data, err, "hello, world")
	}
	if err := b.Delete(t.Context(), key, storage.DeleteOptions{}); err != nil {
		t.Error(err)
	}
}
