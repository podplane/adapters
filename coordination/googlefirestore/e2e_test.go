// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package googlefirestore_test

import (
	"context"
	"crypto/rand"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"cloud.google.com/go/firestore"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/podplane/adapters/coordination"
	"github.com/podplane/adapters/coordination/coordinationtest"
	"github.com/podplane/adapters/coordination/googlefirestore"
	"github.com/podplane/adapters/internal/e2e"
)

// collection is the collection the tests use.
const collection = "adapters-e2e"

// TestFloci runs the coordination conformance tests against Floci's Google
// Cloud emulator, through the client library's emulator support.
func TestFloci(t *testing.T) {
	e2e.Require(t)
	addr := e2e.FlociGoogle(t)
	t.Setenv("FIRESTORE_EMULATOR_HOST", addr)
	s, err := googlefirestore.New(t.Context(), googlefirestore.Config{Project: e2e.GoogleProject, Collection: collection})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	coordinationtest.Run(t, s)
	t.Run("RewriteChangesVersion", func(t *testing.T) { testRewriteChangesVersion(t, s) })
	t.Run("LostAcknowledgement", func(t *testing.T) { testLostAcknowledgement(t, addr) })
}

// TestGoogle runs the coordination conformance tests against the default
// Firestore database of the project named by
// ADAPTERS_E2E_GOOGLE_FIRESTORE_PROJECT, using Application Default
// Credentials. They delete the documents they create.
func TestGoogle(t *testing.T) {
	e2e.Require(t)
	project := os.Getenv("ADAPTERS_E2E_GOOGLE_FIRESTORE_PROJECT")
	if project == "" {
		t.Skip("set ADAPTERS_E2E_GOOGLE_FIRESTORE_PROJECT to run against Firestore")
	}
	s, err := googlefirestore.New(t.Context(), googlefirestore.Config{Project: project, Collection: collection})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	coordinationtest.Run(t, s)
	t.Run("RewriteChangesVersion", func(t *testing.T) { testRewriteChangesVersion(t, s) })
}

// testRewriteChangesVersion checks rewriting a record's value unchanged
// still makes a new version, which the adapter guarantees and S3 doesn't.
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
// version Get reports, when its first commit lands but the response is lost
// and the client retries it.
func testLostAcknowledgement(t *testing.T, addr string) {
	// With FIRESTORE_EMULATOR_HOST set, the client dials its own connection
	// and ignores ours, which has the interceptor.
	t.Setenv("FIRESTORE_EMULATOR_HOST", "")
	var drop atomic.Bool
	conn, err := grpc.NewClient(addr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithUnaryInterceptor(dropCommit(&drop)),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	client, err := firestore.NewClient(t.Context(), e2e.GoogleProject, option.WithGRPCConn(conn))
	if err != nil {
		t.Fatal(err)
	}
	s := googlefirestore.NewFromClient(client, collection)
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

// dropCommit returns an interceptor that, once drop is set, discards the
// next successful Commit response and returns Unavailable instead, as if
// the connection failed after Firestore applied the write. The client
// retries Commit on Unavailable.
func dropCommit(drop *atomic.Bool) grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		err := invoker(ctx, method, req, reply, cc, opts...)
		if err == nil && strings.HasSuffix(method, "/Commit") && drop.CompareAndSwap(true, false) {
			return status.Error(codes.Unavailable, "response lost")
		}
		return err
	}
}
