// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package googlesecretmanager_test

import (
	"context"
	"net"
	"strings"
	"sync"
	"testing"

	secretmanager "cloud.google.com/go/secretmanager/apiv1"
	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/podplane/adapters/secrets"
	"github.com/podplane/adapters/secrets/googlesecretmanager"
)

// faultyServer is a Secret Manager that holds one secret and fails every
// AddSecretVersion to an existing secret, which Floci can't be made to do.
type faultyServer struct {
	secretmanagerpb.UnimplementedSecretManagerServiceServer

	mu sync.Mutex
	// exists is whether the secret exists. CreateSecret sets it.
	exists bool
	// versions is how many versions ListSecretVersions reports, as if
	// another writer had added them.
	versions int
	// onAdd runs when AddSecretVersion fails, such as to cancel the
	// caller's context.
	onAdd func()
	// deleteErr is what DeleteSecret returns.
	deleteErr error
	// created is the request CreateSecret was called with, if it was.
	created *secretmanagerpb.CreateSecretRequest
	// deletedEtag is the etag DeleteSecret was called with, if it was.
	deleted     bool
	deletedEtag string
}

// CreateSecret creates the secret unless it exists.
func (f *faultyServer) CreateSecret(_ context.Context, req *secretmanagerpb.CreateSecretRequest) (*secretmanagerpb.Secret, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.exists {
		return nil, status.Error(codes.AlreadyExists, "secret already exists")
	}
	f.exists, f.created = true, req
	return &secretmanagerpb.Secret{Name: req.GetParent() + "/secrets/" + req.GetSecretId(), Etag: `"created"`}, nil
}

// AddSecretVersion always fails for an existing secret.
func (f *faultyServer) AddSecretVersion(context.Context, *secretmanagerpb.AddSecretVersionRequest) (*secretmanagerpb.SecretVersion, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.exists {
		return nil, status.Error(codes.NotFound, "secret not found")
	}
	if f.onAdd != nil {
		f.onAdd()
	}
	// PermissionDenied, because the client would retry other failures.
	return nil, status.Error(codes.PermissionDenied, "injected failure")
}

// ListSecretVersions reports f.versions versions.
func (f *faultyServer) ListSecretVersions(_ context.Context, req *secretmanagerpb.ListSecretVersionsRequest) (*secretmanagerpb.ListSecretVersionsResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	resp := &secretmanagerpb.ListSecretVersionsResponse{}
	for range f.versions {
		resp.Versions = append(resp.Versions, &secretmanagerpb.SecretVersion{Name: req.GetParent() + "/versions/1"})
	}
	return resp, nil
}

// DeleteSecret records the etag it's called with.
func (f *faultyServer) DeleteSecret(_ context.Context, req *secretmanagerpb.DeleteSecretRequest) (*emptypb.Empty, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted, f.deletedEtag = true, req.GetEtag()
	if f.deleteErr != nil {
		return nil, f.deleteErr
	}
	f.exists = false
	return &emptypb.Empty{}, nil
}

// newFakeStore returns a Store for cfg whose client talks to the fake
// server f in memory.
func newFakeStore(t *testing.T, f secretmanagerpb.SecretManagerServiceServer, cfg googlesecretmanager.Config) *googlesecretmanager.Store {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer()
	secretmanagerpb.RegisterSecretManagerServiceServer(srv, f)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	conn, err := grpc.NewClient("passthrough:///bufconn",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatal(err)
	}
	client, err := secretmanager.NewClient(t.Context(), option.WithGRPCConn(conn))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return googlesecretmanager.NewFromClient(client, cfg)
}

// TestCreateRollback checks that when Create makes a secret but can't add
// its first version, it deletes the secret again, unless another writer has
// added a version.
func TestCreateRollback(t *testing.T) {
	tests := []struct {
		name       string
		versions   int  // Versions another writer added.
		cancel     bool // Cancel Create's context when the add fails.
		wantDelete bool
	}{
		{name: "the add fails", wantDelete: true},
		{name: "after the context is canceled", cancel: true, wantDelete: true},
		{name: "another writer added a version", versions: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := &faultyServer{versions: tc.versions}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancel {
				f.onAdd = cancel
			}
			s := newFakeStore(t, f, googlesecretmanager.Config{Project: "project"})

			_, err := s.Create(ctx, "secret", []byte("value"), secrets.WriteOptions{})
			if err == nil {
				t.Error("Create succeeded, want the failure adding the version")
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.deleted != tc.wantDelete {
				t.Errorf("Create deleted the secret: %t, want %t", f.deleted, tc.wantDelete)
			}
			if tc.wantDelete && f.deletedEtag != `"created"` {
				t.Errorf("Create deleted the secret with etag %q, want the one CreateSecret returned", f.deletedEtag)
			}
		})
	}
}

// TestCreateRollbackFailure checks Create reports both errors when its
// rollback fails too.
func TestCreateRollbackFailure(t *testing.T) {
	f := &faultyServer{deleteErr: status.Error(codes.PermissionDenied, "can't delete")}
	s := newFakeStore(t, f, googlesecretmanager.Config{Project: "project"})
	_, err := s.Create(t.Context(), "secret", []byte("value"), secrets.WriteOptions{})
	if err == nil || !strings.Contains(err.Error(), "injected failure") || !strings.Contains(err.Error(), "couldn't delete the empty secret") {
		t.Errorf("Create returned %v, want both the add's failure and the delete's", err)
	}
}

// TestRegional checks a Store with a location creates regional secrets,
// which have no replication policy, under the location.
func TestRegional(t *testing.T) {
	f := &faultyServer{}
	s := newFakeStore(t, f, googlesecretmanager.Config{Project: "project", Location: "us-central1"})
	_, _ = s.Create(t.Context(), "app/key", []byte("value"), secrets.WriteOptions{})
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.created == nil {
		t.Fatal("Create didn't call CreateSecret")
	}
	if got, want := f.created.GetParent(), "projects/project/locations/us-central1"; got != want {
		t.Errorf("CreateSecret parent is %q, want %q", got, want)
	}
	if f.created.GetSecretId() != "app_key" || f.created.GetSecret().GetReplication() != nil {
		t.Errorf("CreateSecret made %q with replication %v, want app_key with none", f.created.GetSecretId(), f.created.GetSecret().GetReplication())
	}
}
