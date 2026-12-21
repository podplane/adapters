// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package awsdynamodb_test

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsmiddleware "github.com/aws/aws-sdk-go-v2/aws/middleware"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/aws/smithy-go/middleware"

	"github.com/podplane/adapters/coordination"
	"github.com/podplane/adapters/coordination/awsdynamodb"
	"github.com/podplane/adapters/coordination/coordinationtest"
	"github.com/podplane/adapters/internal/e2e"
)

// TestFloci runs the coordination conformance tests against Floci's AWS
// emulator, in a table it creates.
func TestFloci(t *testing.T) {
	e2e.Require(t)
	endpoint := e2e.FlociAWS(t)
	const table = "adapters-e2e"
	client := newClient(t, endpoint)
	createTable(t, client, table)

	s := awsdynamodb.NewFromClient(client, table)
	coordinationtest.Run(t, s)
	t.Run("RewriteChangesVersion", func(t *testing.T) { testRewriteChangesVersion(t, s) })
	t.Run("LostAcknowledgement", func(t *testing.T) { testLostAcknowledgement(t, endpoint, table) })
	t.Run("MissingTable", func(t *testing.T) {
		// A missing table is a configuration error, not a missing record.
		_, err := awsdynamodb.NewFromClient(client, "missing").Get(t.Context(), "key")
		var notFound *types.ResourceNotFoundException
		if errors.Is(err, coordination.ErrNotFound) || !errors.As(err, &notFound) {
			t.Errorf("Get from a missing table returned %v, want a ResourceNotFoundException that isn't ErrNotFound", err)
		}
	})
	t.Run("New", func(t *testing.T) {
		s, err := awsdynamodb.New(t.Context(), awsdynamodb.Config{Table: table, Endpoint: endpoint})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Put(t.Context(), "new/record", []byte("x"), coordination.PutOptions{}); err != nil {
			t.Errorf("Put through a Store from New: %v", err)
		}
		if err := s.Delete(t.Context(), "new/record"); err != nil {
			t.Error(err)
		}
	})
}

// TestAWS runs the coordination conformance tests against a real table
// named by ADAPTERS_E2E_AWS_DYNAMODB_TABLE, using the SDK's default
// credentials. They delete the records they create.
func TestAWS(t *testing.T) {
	e2e.Require(t)
	table := os.Getenv("ADAPTERS_E2E_AWS_DYNAMODB_TABLE")
	if table == "" {
		t.Skip("set ADAPTERS_E2E_AWS_DYNAMODB_TABLE to run against Amazon DynamoDB")
	}
	s, err := awsdynamodb.New(t.Context(), awsdynamodb.Config{Table: table})
	if err != nil {
		t.Fatal(err)
	}
	coordinationtest.Run(t, s)
	t.Run("RewriteChangesVersion", func(t *testing.T) { testRewriteChangesVersion(t, s) })
}

// testRewriteChangesVersion checks rewriting a record's value unchanged
// still makes a new version, which DynamoDB guarantees and S3 doesn't.
func testRewriteChangesVersion(t *testing.T, s coordination.Store) {
	key := "rewrite/" + rand.Text()
	t.Cleanup(func() { _ = s.Delete(context.Background(), key) })
	first, err := s.Put(t.Context(), key, []byte("same"), coordination.PutOptions{})
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.Put(t.Context(), key, []byte("same"), coordination.PutOptions{IfMatch: first.Version})
	if err != nil {
		t.Fatal(err)
	}
	if second.Version == first.Version {
		t.Errorf("rewriting the same value kept version %q, want a new version", first.Version)
	}
}

// testLostAcknowledgement checks a conditional Put succeeds, with the
// version Get reports, when its first attempt lands but the response is
// lost and the SDK retries it.
func testLostAcknowledgement(t *testing.T, endpoint, table string) {
	var drop atomic.Bool
	client := newClient(t, endpoint, func(o *dynamodb.Options) {
		o.APIOptions = append(o.APIOptions, func(stack *middleware.Stack) error {
			return stack.Deserialize.Add(dropResponse(&drop), middleware.Before)
		})
	})
	s := awsdynamodb.NewFromClient(client, table)
	key := "lost-ack/" + rand.Text()
	t.Cleanup(func() { _ = s.Delete(context.Background(), key) })

	check := func(name string, opts coordination.PutOptions) coordination.Version {
		t.Helper()
		drop.Store(true)
		put, err := s.Put(t.Context(), key, []byte(name), opts)
		if drop.Load() {
			t.Fatalf("%s: the response wasn't dropped", name)
		}
		if err != nil {
			t.Fatalf("%s whose first response was lost returned %v, want success", name, err)
		}
		got, err := s.Get(t.Context(), key)
		if err != nil || got.Version != put.Version || string(got.Value) != name {
			t.Errorf("Get after %s returned %q, version %q, %v, want %q with version %q", name, got.Value, got.Version, err, name, put.Version)
		}
		return put.Version
	}
	v := check("create", coordination.PutOptions{IfNotExist: true})
	check("update", coordination.PutOptions{IfMatch: v})
}

// dropResponse returns middleware that, once drop is set, discards the next
// successful PutItem response and returns a retryable error instead, as if
// the connection failed after DynamoDB applied the write.
func dropResponse(drop *atomic.Bool) middleware.DeserializeMiddleware {
	return middleware.DeserializeMiddlewareFunc("DropResponse", func(ctx context.Context, in middleware.DeserializeInput, next middleware.DeserializeHandler) (middleware.DeserializeOutput, middleware.Metadata, error) {
		out, md, err := next.HandleDeserialize(ctx, in)
		if err == nil && awsmiddleware.GetOperationName(ctx) == "PutItem" && drop.CompareAndSwap(true, false) {
			return out, md, lostResponse{}
		}
		return out, md, err
	})
}

// lostResponse is a retryable error, which the SDK's retryer retries.
type lostResponse struct{}

// Error describes the error.
func (lostResponse) Error() string { return "response lost" }

// RetryableError tells the SDK's retryer to retry the request.
func (lostResponse) RetryableError() bool { return true }

// newClient returns a client for Floci's endpoint, with the config
// FlociAWS set up.
func newClient(t *testing.T, endpoint string, optFns ...func(*dynamodb.Options)) *dynamodb.Client {
	t.Helper()
	cfg, err := config.LoadDefaultConfig(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return dynamodb.NewFromConfig(cfg, append([]func(*dynamodb.Options){func(o *dynamodb.Options) {
		o.BaseEndpoint = aws.String(endpoint)
	}}, optFns...)...)
}

// createTable creates a table with the schema awsdynamodb documents, and
// waits for it to be active.
func createTable(t *testing.T, client *dynamodb.Client, table string) {
	t.Helper()
	_, err := client.CreateTable(t.Context(), &dynamodb.CreateTableInput{
		TableName:            aws.String(table),
		AttributeDefinitions: []types.AttributeDefinition{{AttributeName: aws.String("key"), AttributeType: types.ScalarAttributeTypeS}},
		KeySchema:            []types.KeySchemaElement{{AttributeName: aws.String("key"), KeyType: types.KeyTypeHash}},
		BillingMode:          types.BillingModePayPerRequest,
	})
	if err != nil {
		t.Fatalf("creating table: %v", err)
	}
	if err := dynamodb.NewTableExistsWaiter(client).Wait(t.Context(), &dynamodb.DescribeTableInput{TableName: aws.String(table)}, time.Minute); err != nil {
		t.Fatalf("waiting for table: %v", err)
	}
}
