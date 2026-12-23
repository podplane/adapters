// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package googlesecretmanager_test

import (
	"context"
	"errors"
	"maps"
	"strings"
	"sync"
	"testing"

	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/podplane/adapters/secrets"
	"github.com/podplane/adapters/secrets/googlesecretmanager"
)

// secretName is the resource name of the secret Destroy's tests destroy.
const secretName = "projects/project/secrets/app_key"

// destroyServer is a Secret Manager holding one secret, with etags, which
// Floci doesn't return. It records the etags Destroy sends.
type destroyServer struct {
	secretmanagerpb.UnimplementedSecretManagerServiceServer

	mu sync.Mutex
	// missing means the secret doesn't exist.
	missing bool
	// etags are the secret's etag for each GetSecret in turn, the last
	// repeating, as if another writer changed it in between.
	etags []string
	gets  int
	// versions are the secret's versions, by number.
	versions []*secretmanagerpb.SecretVersion
	// staleVersions makes DestroySecretVersion reject every etag, as if
	// the versions changed after they were listed.
	staleVersions bool
	// pending makes DestroySecretVersion schedule destruction instead,
	// leaving versions disabled, as Secret Manager's delayed destruction
	// does.
	pending bool
	// deleteErr is what DeleteSecret returns.
	deleteErr error

	// destroyed maps each version DestroySecretVersion was called for to
	// the etag it was sent.
	destroyed map[string]string
	// deleted means DeleteSecret was called, with deletedEtag.
	deleted     bool
	deletedEtag string
}

// version returns a version of the secret.
func version(n string, state secretmanagerpb.SecretVersion_State, etag string) *secretmanagerpb.SecretVersion {
	return &secretmanagerpb.SecretVersion{Name: secretName + "/versions/" + n, State: state, Etag: etag}
}

// GetSecret returns the secret with its next etag.
func (f *destroyServer) GetSecret(_ context.Context, req *secretmanagerpb.GetSecretRequest) (*secretmanagerpb.Secret, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.missing {
		return nil, status.Error(codes.NotFound, "secret not found")
	}
	etag := f.etags[min(f.gets, len(f.etags)-1)]
	f.gets++
	return &secretmanagerpb.Secret{Name: req.GetName(), Etag: etag}, nil
}

// ListSecretVersions returns every version in one page.
func (f *destroyServer) ListSecretVersions(context.Context, *secretmanagerpb.ListSecretVersionsRequest) (*secretmanagerpb.ListSecretVersionsResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return &secretmanagerpb.ListSecretVersionsResponse{Versions: f.versions}, nil
}

// DestroySecretVersion records the etag it's sent, and destroys the version
// if the etag matches.
func (f *destroyServer) DestroySecretVersion(_ context.Context, req *secretmanagerpb.DestroySecretVersionRequest) (*secretmanagerpb.SecretVersion, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.destroyed == nil {
		f.destroyed = make(map[string]string)
	}
	f.destroyed[req.GetName()] = req.GetEtag()
	for _, v := range f.versions {
		switch {
		case v.GetName() != req.GetName():
		case f.staleVersions || req.GetEtag() != v.GetEtag():
			return nil, status.Error(codes.FailedPrecondition, "etag doesn't match")
		case f.pending:
			return &secretmanagerpb.SecretVersion{Name: v.GetName(), State: secretmanagerpb.SecretVersion_DISABLED, Etag: `"scheduled"`}, nil
		default:
			return &secretmanagerpb.SecretVersion{Name: v.GetName(), State: secretmanagerpb.SecretVersion_DESTROYED, Etag: `"destroyed"`}, nil
		}
	}
	return nil, status.Error(codes.NotFound, "version not found")
}

// DeleteSecret records the etag it's sent.
func (f *destroyServer) DeleteSecret(_ context.Context, req *secretmanagerpb.DeleteSecretRequest) (*emptypb.Empty, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted, f.deletedEtag = true, req.GetEtag()
	if f.deleteErr != nil {
		return nil, f.deleteErr
	}
	return &emptypb.Empty{}, nil
}

// TestDestroyEtags checks Destroy destroys only disabled versions, each with
// its own etag, then deletes the secret with the etag it read first.
func TestDestroyEtags(t *testing.T) {
	f := &destroyServer{
		etags: []string{`"secret"`},
		versions: []*secretmanagerpb.SecretVersion{
			version("1", secretmanagerpb.SecretVersion_DISABLED, `"v1"`),
			version("2", secretmanagerpb.SecretVersion_DESTROYED, `"v2"`),
			version("3", secretmanagerpb.SecretVersion_DISABLED, `"v3"`),
		},
	}
	s := newFakeStore(t, f, googlesecretmanager.Config{Project: "project"})
	if err := s.Destroy(t.Context(), "app_key"); err != nil {
		t.Fatalf("Destroy: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	want := map[string]string{secretName + "/versions/1": `"v1"`, secretName + "/versions/3": `"v3"`}
	if !maps.Equal(f.destroyed, want) {
		t.Errorf("Destroy destroyed versions with etags %v, want %v", f.destroyed, want)
	}
	if !f.deleted || f.deletedEtag != `"secret"` {
		t.Errorf("Destroy deleted the secret: %t, with etag %q, want true with %q", f.deleted, f.deletedEtag, `"secret"`)
	}
}

// TestDestroyRefuses checks Destroy refuses secrets it can't safely
// destroy, or that the server stops it destroying, and reports why.
func TestDestroyRefuses(t *testing.T) {
	disabled := func() []*secretmanagerpb.SecretVersion {
		return []*secretmanagerpb.SecretVersion{version("1", secretmanagerpb.SecretVersion_DISABLED, `"v1"`)}
	}
	tests := []struct {
		name string
		f    *destroyServer
		// want is part of the error, or the error it must match.
		want    string
		wantErr error
		// wantDestroyed means Destroy gets as far as destroying versions.
		wantDestroyed bool
		// wantDeleted means Destroy gets as far as deleting the secret.
		wantDeleted bool
	}{
		{
			name:    "missing secret",
			f:       &destroyServer{missing: true},
			wantErr: secrets.ErrNotFound,
		},
		{
			name: "secret without an etag",
			f:    &destroyServer{etags: []string{""}, versions: disabled()},
			want: "without its etag",
		},
		{
			name: "no versions",
			f:    &destroyServer{etags: []string{`"secret"`}},
			want: "no versions",
		},
		{
			name: "an enabled version",
			f: &destroyServer{etags: []string{`"secret"`}, versions: []*secretmanagerpb.SecretVersion{
				version("1", secretmanagerpb.SecretVersion_DISABLED, `"v1"`),
				version("2", secretmanagerpb.SecretVersion_ENABLED, `"v2"`),
			}},
			wantErr: secrets.ErrActive,
		},
		{
			name: "version without an etag",
			f: &destroyServer{etags: []string{`"secret"`}, versions: []*secretmanagerpb.SecretVersion{
				version("1", secretmanagerpb.SecretVersion_DISABLED, ""),
			}},
			want: "version without its etag",
		},
		{
			name: "secret changed after listing",
			f:    &destroyServer{etags: []string{`"secret"`, `"replaced"`}, versions: disabled()},
			want: "changed during destroy",
		},
		{
			name:          "stale version etag",
			f:             &destroyServer{etags: []string{`"secret"`}, versions: disabled(), staleVersions: true},
			want:          "etag doesn't match",
			wantDestroyed: true,
		},
		{
			name:          "destruction pending",
			f:             &destroyServer{etags: []string{`"secret"`}, versions: disabled(), pending: true},
			want:          "pending destruction",
			wantDestroyed: true,
		},
		{
			name:          "stale secret etag",
			f:             &destroyServer{etags: []string{`"secret"`}, versions: disabled(), deleteErr: status.Error(codes.FailedPrecondition, "etag doesn't match")},
			want:          "etag doesn't match",
			wantDestroyed: true,
			wantDeleted:   true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newFakeStore(t, tc.f, googlesecretmanager.Config{Project: "project"})
			err := s.Destroy(t.Context(), "app_key")
			switch {
			case err == nil:
				t.Fatal("Destroy succeeded, want an error")
			case tc.wantErr != nil && !errors.Is(err, tc.wantErr):
				t.Errorf("Destroy returned %v, want %v", err, tc.wantErr)
			case tc.wantErr == nil && (errors.Is(err, secrets.ErrNotFound) || !strings.Contains(err.Error(), tc.want)):
				t.Errorf("Destroy returned %v, want an error mentioning %q", err, tc.want)
			}
			tc.f.mu.Lock()
			defer tc.f.mu.Unlock()
			if destroyed := len(tc.f.destroyed) > 0; destroyed != tc.wantDestroyed {
				t.Errorf("Destroy destroyed versions: %t, want %t", destroyed, tc.wantDestroyed)
			}
			if tc.f.deleted != tc.wantDeleted {
				t.Errorf("Destroy deleted the secret: %t, want %t", tc.f.deleted, tc.wantDeleted)
			}
		})
	}
}
