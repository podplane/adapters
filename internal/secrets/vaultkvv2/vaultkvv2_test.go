// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package vaultkvv2_test

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/podplane/adapters/internal/secrets/vaultkvv2"
	"github.com/podplane/adapters/secrets"
)

// newStore returns a Store that talks to handler.
func newStore(t *testing.T, handler http.HandlerFunc, cfg vaultkvv2.Config) *vaultkvv2.Store {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	cfg.Address = server.URL + "/"
	if cfg.Token == "" {
		cfg.Token = "token"
	}
	s, err := vaultkvv2.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// TestRequests checks the paths, headers and bodies the Store sends.
func TestRequests(t *testing.T) {
	var got *http.Request
	var body string
	s := newStore(t, func(w http.ResponseWriter, r *http.Request) {
		got = r
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		_, _ = io.WriteString(w, `{"data":{"version":3,"data":{"value":"v"},"metadata":{"version":3}}}`)
	}, vaultkvv2.Config{MountPath: "/kv/", Namespace: "team/", Token: "s3cret"})

	if _, err := s.GetVersion(t.Context(), "app/db-password", "3"); err != nil {
		t.Fatal(err)
	}
	if got.Method != http.MethodGet || got.URL.EscapedPath() != "/v1/kv/data/app/db-password" || got.URL.Query().Get("version") != "3" {
		t.Errorf("GetVersion sent %s %s, want GET /v1/kv/data/app/db-password?version=3", got.Method, got.URL)
	}
	if got.Header.Get("X-Vault-Token") != "s3cret" || got.Header.Get("X-Vault-Namespace") != "team" {
		t.Errorf("GetVersion sent token %q and namespace %q, want s3cret and team", got.Header.Get("X-Vault-Token"), got.Header.Get("X-Vault-Namespace"))
	}

	if _, err := s.Create(t.Context(), "app/key", []byte("v"), secrets.WriteOptions{}); err != nil {
		t.Fatal(err)
	}
	var sent struct {
		Data    map[string]string `json:"data"`
		Options map[string]int    `json:"options"`
	}
	if err := json.Unmarshal([]byte(body), &sent); err != nil {
		t.Fatalf("decoding Create body %q: %v", body, err)
	}
	cas, hasCAS := sent.Options["cas"]
	if got.Method != http.MethodPost || got.URL.Path != "/v1/kv/data/app/key" || sent.Data["value"] != "v" || !hasCAS || cas != 0 {
		t.Errorf("Create sent %s %s with %s, want POST /v1/kv/data/app/key with the value and cas 0", got.Method, got.URL.Path, body)
	}
}

// TestErrors checks how the Store maps the server's error responses.
func TestErrors(t *testing.T) {
	s := newStore(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"errors":["check-and-set parameter did not match the current version"]}`)
		case r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		case strings.HasSuffix(r.URL.Path, "/denied"):
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"errors":["permission denied"]}`)
		case strings.HasSuffix(r.URL.Path, "/other-fields"):
			_, _ = io.WriteString(w, `{"data":{"data":{"username":"u"},"metadata":{"version":1}}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"errors":[]}`)
		}
	}, vaultkvv2.Config{})

	if _, err := s.Get(t.Context(), "missing"); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("Get of a missing secret returned %v, want ErrNotFound", err)
	}
	if _, err := s.GetVersion(t.Context(), "x", "latest"); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("GetVersion with a non-numeric version returned %v, want ErrNotFound", err)
	}
	if _, err := s.Create(t.Context(), "x", []byte("v"), secrets.WriteOptions{}); !errors.Is(err, secrets.ErrAlreadyExists) {
		t.Errorf("Create with a failed check-and-set returned %v, want ErrAlreadyExists", err)
	}
	if _, err := s.Create(t.Context(), "x", []byte{0xff}, secrets.WriteOptions{}); !errors.Is(err, secrets.ErrInvalidValue) {
		t.Errorf("Create of invalid UTF-8 returned %v, want ErrInvalidValue", err)
	}
	if _, err := s.Get(t.Context(), "denied"); err == nil || errors.Is(err, secrets.ErrNotFound) || !strings.Contains(err.Error(), "Forbidden: permission denied") {
		t.Errorf("Get of a forbidden secret returned %v, want the server's permission error", err)
	}
	if _, err := s.Get(t.Context(), "other-fields"); err == nil || !strings.Contains(err.Error(), `no "value" field`) {
		t.Errorf("Get of a secret without a value field returned %v, want an error naming the field", err)
	}
	if err := s.Destroy(t.Context(), "missing"); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("Destroy of a missing secret returned %v, want ErrNotFound", err)
	}
}

// TestListRecurses checks List walks into subdirectories and skips empty
// ones. The server has no metadata, so every status is unknown.
func TestListRecurses(t *testing.T) {
	// empty-dir/ lists as not found, as KV does once a directory's last
	// secret is deleted. App_Config and app-dir/Bad aren't portable names,
	// as another tool might write, but they're KV paths, so List returns
	// them.
	dirs := map[string][]string{
		"/v1/secret/metadata/":                {"App_Config", "app-a", "app-dir/", "empty-dir/", "other"},
		"/v1/secret/metadata/app-dir/":        {"Bad", "x", "nested/"},
		"/v1/secret/metadata/app-dir/nested/": {"y"},
		"/v1/secret/metadata/team/":           {"app-1", "z"},
	}
	s := newStore(t, func(w http.ResponseWriter, r *http.Request) {
		keys, ok := dirs[r.URL.Path]
		if r.Method != "LIST" || !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"keys": keys}})
	}, vaultkvv2.Config{})

	tests := map[string][]string{
		"app":      {"app-a", "app-dir/Bad", "app-dir/nested/y", "app-dir/x"},
		"":         {"App_Config", "app-a", "app-dir/Bad", "app-dir/nested/y", "app-dir/x", "other"},
		"team/app": {"team/app-1"},
		"missing/": nil,
	}
	for prefix, want := range tests {
		got, err := s.List(t.Context(), prefix)
		if err != nil {
			t.Fatalf("List(%q): %v", prefix, err)
		}
		var names []string
		for _, e := range got {
			names = append(names, e.Name)
			if e.Status != secrets.StatusUnknown {
				t.Errorf("List(%q) returned %s as %s, want unknown when its metadata can't be read", prefix, e.Name, e.Status)
			}
		}
		if !slices.Equal(names, want) {
			t.Errorf("List(%q) = %q, want %q", prefix, names, want)
		}
	}
}

// TestNewValidates checks New rejects a missing address or token and a bad
// CA file.
func TestNewValidates(t *testing.T) {
	if _, err := vaultkvv2.New(vaultkvv2.Config{Token: "t"}); err == nil {
		t.Error("New without an address succeeded")
	}
	if _, err := vaultkvv2.New(vaultkvv2.Config{Address: "http://x"}); err == nil {
		t.Error("New without a token succeeded")
	}
	bad := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(bad, []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := vaultkvv2.New(vaultkvv2.Config{Address: "https://x", Token: "t", CACert: bad}); err == nil || !strings.Contains(err.Error(), "no certificates") {
		t.Errorf("New with an invalid CA file returned %v, want an error", err)
	}
}
