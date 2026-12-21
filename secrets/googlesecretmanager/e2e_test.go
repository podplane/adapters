// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package googlesecretmanager_test

import (
	"cmp"
	"context"
	"errors"
	"os"
	"slices"
	"testing"

	secretmanager "cloud.google.com/go/secretmanager/apiv1"
	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/podplane/adapters/internal/e2e"
	"github.com/podplane/adapters/secrets"
	"github.com/podplane/adapters/secrets/googlesecretmanager"
	"github.com/podplane/adapters/secrets/secretstest"
)

// TestFloci runs the secrets conformance tests against Floci's Google Cloud
// emulator.
func TestFloci(t *testing.T) {
	e2e.Require(t)
	addr := e2e.FlociGoogle(t)
	client, err := secretmanager.NewClient(t.Context(),
		option.WithEndpoint(addr),
		option.WithoutAuthentication(),
		option.WithGRPCDialOption(grpc.WithTransportCredentials(insecure.NewCredentials())),
		option.WithGRPCDialOption(grpc.WithUnaryInterceptor(addEtags)),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	s := googlesecretmanager.NewFromClient(client, googlesecretmanager.Config{Project: e2e.GoogleProject})
	secretstest.Run(t, s, secretstest.Options{DestroyArchivedOnly: true})
	t.Run("BackendNames", func(t *testing.T) { testBackendNames(t, s, client) })
	t.Run("MalformedVersion", func(t *testing.T) {
		created, err := s.Create(t.Context(), "malformed-version", []byte("x"), secrets.WriteOptions{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { destroy(s, "malformed-version") })
		for _, v := range []string{"", "0", "-1", "latest", created.Version + "/x"} {
			if _, err := s.GetVersion(t.Context(), "malformed-version", v); !errors.Is(err, secrets.ErrNotFound) {
				t.Errorf("GetVersion(%q) returned %v, want ErrNotFound", v, err)
			}
		}
	})
}

// addEtags gives the secrets and versions in Floci's responses the etags
// Secret Manager always returns, which Floci leaves out, so Destroy's etag
// checks have something to check. Floci ignores the etags sent back.
func addEtags(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	if err := invoker(ctx, method, req, reply, cc, opts...); err != nil {
		return err
	}
	switch r := reply.(type) {
	case *secretmanagerpb.Secret:
		r.Etag = cmp.Or(r.Etag, `"floci"`)
	case *secretmanagerpb.ListSecretVersionsResponse:
		for _, v := range r.GetVersions() {
			v.Etag = cmp.Or(v.Etag, `"floci"`)
		}
	}
	return nil
}

// testBackendNames checks secrets get the IDs the Podplane operator gives
// them, and that List skips secrets whose IDs aren't valid names.
func testBackendNames(t *testing.T, s *googlesecretmanager.Store, client *secretmanager.Client) {
	const name = "backend-names/platform/binding/api-key"
	if _, err := s.Create(t.Context(), name, []byte("v"), secrets.WriteOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { destroy(s, name) })
	secretName := "projects/" + e2e.GoogleProject + "/secrets/"
	resp, err := client.AccessSecretVersion(t.Context(), &secretmanagerpb.AccessSecretVersionRequest{Name: secretName + "backend-names_platform_binding_api-key/versions/latest"})
	if err != nil || string(resp.GetPayload().GetData()) != "v" {
		t.Errorf("reading backend-names_platform_binding_api-key directly returned %v, want the value Create wrote", err)
	}

	const foreign = "backend-names_Other-Tool"
	_, err = client.CreateSecret(t.Context(), &secretmanagerpb.CreateSecretRequest{
		Parent:   "projects/" + e2e.GoogleProject,
		SecretId: foreign,
		Secret:   &secretmanagerpb.Secret{Replication: &secretmanagerpb.Replication{Replication: &secretmanagerpb.Replication_Automatic_{Automatic: &secretmanagerpb.Replication_Automatic{}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = client.DeleteSecret(context.Background(), &secretmanagerpb.DeleteSecretRequest{Name: secretName + foreign})
	})
	want := []secrets.Entry{{Name: name, Status: secrets.StatusActive}}
	if got, err := s.List(t.Context(), "backend-names/"); err != nil || !slices.Equal(got, want) {
		t.Errorf("List returned %v, %v, want only %q", got, err, name)
	}
}

// destroy archives and destroys a secret, ignoring errors, for cleanups.
func destroy(s *googlesecretmanager.Store, name string) {
	ctx := context.Background()
	_ = s.Archive(ctx, name)
	_ = s.Destroy(ctx, name)
}

// TestGoogle runs the secrets conformance tests against Secret Manager in
// the project named by ADAPTERS_E2E_GOOGLE_PROJECT, using Application
// Default Credentials.
func TestGoogle(t *testing.T) {
	e2e.Require(t)
	project := os.Getenv("ADAPTERS_E2E_GOOGLE_PROJECT")
	if project == "" {
		t.Skip("set ADAPTERS_E2E_GOOGLE_PROJECT to run against Google Secret Manager")
	}
	s, err := googlesecretmanager.New(t.Context(), googlesecretmanager.Config{Project: project})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	secretstest.Run(t, s, secretstest.Options{DestroyArchivedOnly: true})
}

// TestNewRequiresProject checks New rejects a Config without a project.
func TestNewRequiresProject(t *testing.T) {
	if _, err := googlesecretmanager.New(t.Context(), googlesecretmanager.Config{}); err == nil {
		t.Error("New accepted a Config without a project")
	}
}
