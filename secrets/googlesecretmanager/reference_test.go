// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package googlesecretmanager_test

import (
	"context"
	"errors"
	"path"
	"strings"
	"testing"

	secretmanager "cloud.google.com/go/secretmanager/apiv1"
	pb "cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/podplane/adapters/secrets"
	"github.com/podplane/adapters/secrets/googlesecretmanager"
)

// TestSplitReference checks configuration paths with and without a version.
func TestSplitReference(t *testing.T) {
	for _, name := range []string{"app_key", secretName, "projects/123/locations/us-central1/secrets/api-key"} {
		for _, version := range []string{"", "17", "latest", "Prod_1-a"} {
			ref := name
			if version != "" {
				ref += "/versions/" + version
			}
			got, v, err := googlesecretmanager.SplitReference(ref)
			if err != nil || got != name || v != version {
				t.Errorf("SplitReference(%q) = %q, %q, %v; want %q, %q", ref, got, v, err, name, version)
			}
		}
	}
	for _, ref := range []string{"", "projects//secrets/key", "projects/p/locations//secrets/key", "projects/p/secrets/.",
		secretName + "/versions/", secretName + "/versions/0", secretName + "/versions/a/b", "key/versions/bad.alias"} {
		if _, _, err := googlesecretmanager.SplitReference(ref); !errors.Is(err, secrets.ErrInvalidName) {
			t.Errorf("SplitReference(%q) returned %v, want ErrInvalidName", ref, err)
		}
	}
}

// TestReferenceErrors checks invalid targets fail before any RPC.
func TestReferenceErrors(t *testing.T) {
	ctx := t.Context()
	s := googlesecretmanager.NewFromClient(nil, googlesecretmanager.Config{})
	if _, err := s.Get(ctx, "key"); !errors.Is(err, secrets.ErrInvalidName) || !strings.Contains(err.Error(), "project") {
		t.Errorf("Get without project: %v", err)
	}
	if _, err := s.List(ctx, ""); err == nil || !strings.Contains(err.Error(), "project") {
		t.Errorf("List without project: %v", err)
	}
	regional := "projects/other/locations/us-central1/secrets/key"
	if _, err := s.Get(ctx, regional); !errors.Is(err, secrets.ErrInvalidName) {
		t.Errorf("global endpoint accepted regional name: %v", err)
	}
	s = googlesecretmanager.NewFromClient(nil, googlesecretmanager.Config{Project: "default", Location: "us-east1"})
	for _, name := range []string{secretName, regional, "projects/p/locations/us-east1/secrets/key/versions/latest"} {
		_, get := s.Get(ctx, name)
		_, read := s.GetVersion(ctx, name, "1")
		_, create := s.Create(ctx, name, nil)
		_, update := s.Update(ctx, name, nil)
		_, list := s.List(ctx, name)
		for _, err := range []error{get, read, create, update, list, s.Archive(ctx, name), s.Restore(ctx, name), s.Destroy(ctx, name)} {
			if !errors.Is(err, secrets.ErrInvalidName) {
				t.Errorf("%q: got %v, want ErrInvalidName", name, err)
			}
		}
	}
}

// TestReferenceLifecycle checks the resource sent on every RPC, including
// state checks and destructive calls. The fake client answers in sequence.
func TestReferenceLifecycle(t *testing.T) {
	for _, tc := range []struct {
		cfg    googlesecretmanager.Config
		parent string
	}{
		{googlesecretmanager.Config{Project: "default"}, "projects/other"},
		{googlesecretmanager.Config{Location: "us-central1"}, "projects/123/locations/us-central1"},
	} {
		t.Run(tc.parent, func(t *testing.T) {
			ctx := t.Context()
			name := tc.parent + "/secrets/app_key"
			latest := name + "/versions/latest"
			second := name + "/versions/2"
			secret := &pb.Secret{Name: name, Etag: "secret"}
			canonical := strings.Replace(name, "projects/other/", "projects/456/", 1)
			prefix := tc.parent + "/secrets/"
			listed := &pb.ListSecretsResponse{Secrets: []*pb.Secret{{Name: canonical}}}
			if tc.cfg.Location == "" {
				prefix += "app_"
				listed.Secrets = append(listed.Secrets, &pb.Secret{Name: "projects/456/secrets/unrelated"})
			}
			first := &pb.SecretVersion{Name: name + "/versions/1", State: pb.SecretVersion_ENABLED}
			enabled := &pb.SecretVersion{Name: second, State: pb.SecretVersion_ENABLED}
			disabled := &pb.SecretVersion{Name: second, State: pb.SecretVersion_DISABLED, Etag: "version"}
			calls := []struct {
				method, target string
				reply          proto.Message
			}{
				{"CreateSecret", tc.parent, secret},
				{"AddSecretVersion", name, first},
				{"GetSecretVersion", latest, first},
				{"AddSecretVersion", name, enabled},
				{"ListSecrets", tc.parent, listed},
				{"GetSecretVersion", canonical + "/versions/latest", enabled},
				{"AccessSecretVersion", latest, &pb.AccessSecretVersionResponse{Name: second, Payload: &pb.SecretPayload{Data: []byte("two")}}},
				{"AccessSecretVersion", name + "/versions/stable", &pb.AccessSecretVersionResponse{Name: first.Name, Payload: &pb.SecretPayload{Data: []byte("one")}}},
				{"ListSecretVersions", name, &pb.ListSecretVersionsResponse{Versions: []*pb.SecretVersion{enabled}}},
				{"DisableSecretVersion", second, disabled},
				{"GetSecretVersion", latest, disabled},
				{"EnableSecretVersion", second, enabled},
				{"ListSecretVersions", name, &pb.ListSecretVersionsResponse{Versions: []*pb.SecretVersion{enabled}}},
				{"DisableSecretVersion", second, disabled},
				{"GetSecret", name, secret},
				{"ListSecretVersions", name, &pb.ListSecretVersionsResponse{Versions: []*pb.SecretVersion{disabled}}},
				{"GetSecret", name, secret},
				{"DestroySecretVersion", second, &pb.SecretVersion{Name: second, State: pb.SecretVersion_DESTROYED}},
				{"DeleteSecret", name, &emptypb.Empty{}},
			}
			fake := func(_ context.Context, method string, req, reply any, _ *grpc.ClientConn, _ grpc.UnaryInvoker, _ ...grpc.CallOption) error {
				if len(calls) == 0 || path.Base(method) != calls[0].method {
					t.Fatalf("unexpected RPC %s: %v", method, req)
				}
				want := calls[0]
				calls = calls[1:]
				var target string
				switch r := req.(type) {
				case interface{ GetParent() string }:
					target = r.GetParent()
				case interface{ GetName() string }:
					target = r.GetName()
				}
				if target != want.target {
					t.Fatalf("%s target %q, want %q", method, target, want.target)
				}
				if r, ok := req.(*pb.CreateSecretRequest); ok {
					if r.SecretId != "app_key" || (r.Secret.Replication == nil) != (tc.cfg.Location != "") {
						t.Fatalf("wrong secret ID or replication: %v", r)
					}
				}
				proto.Merge(reply.(proto.Message), want.reply)
				return nil
			}
			conn, err := grpc.NewClient("passthrough:///fake", grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithUnaryInterceptor(fake))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = conn.Close() })
			client, err := secretmanager.NewClient(ctx, option.WithGRPCConn(conn))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = client.Close() })
			s := googlesecretmanager.NewFromClient(client, tc.cfg)
			if got, err := s.Create(ctx, name, []byte("one")); err != nil || got.Name != name || got.Version != "1" {
				t.Fatalf("Create: %v, %v", got, err)
			}
			if got, err := s.Update(ctx, name, []byte("two")); err != nil || got.Name != name || got.Version != "2" {
				t.Fatalf("Update: %v, %v", got, err)
			}
			entries, err := s.List(ctx, prefix)
			if err != nil || len(entries) != 1 || entries[0].Name != name || entries[0].Status != secrets.StatusActive {
				t.Fatalf("List(%q): %v, %v", prefix, entries, err)
			}
			if got, err := s.Get(ctx, entries[0].Name); err != nil || got.Name != name || got.Version != "2" || string(got.Value) != "two" {
				t.Fatalf("Get: %v, %v", got, err)
			}
			if got, err := s.GetVersion(ctx, name, "stable"); err != nil || got.Name != name || got.Version != "1" || string(got.Value) != "one" {
				t.Fatalf("GetVersion: %v, %v", got, err)
			}
			for _, op := range []func(context.Context, string) error{s.Archive, s.Restore, s.Archive, s.Destroy} {
				if err := op(ctx, name); err != nil {
					t.Fatal(err)
				}
			}
			if len(calls) != 0 {
				t.Errorf("missing RPCs: %v", calls)
			}
		})
	}
}
