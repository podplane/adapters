// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package azurekeyvault_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/security/keyvault/azsecrets"

	"github.com/podplane/adapters/secrets"
	"github.com/podplane/adapters/secrets/azurekeyvault"
)

const (
	homeVault  = "https://home.vault.azure.net"
	otherVault = "https://other.vault.azure.net"
	secretURL  = otherVault + "/secrets/DB-key"
	versionID  = "0123456789abcdef0123456789abcdef"
)

// TestSplitReference checks that only Azure origins can be selected by a reference.
func TestSplitReference(t *testing.T) {
	t.Parallel()
	for _, ref := range []string{"DB-key", secretURL, "https://gov.vault.usgovcloudapi.net/secrets/key", "https://china.vault.azure.cn/secrets/key"} {
		if name, version, err := azurekeyvault.SplitReference(ref); err != nil || name != ref || version != "" {
			t.Errorf("SplitReference(%q) = %q, %q, %v", ref, name, version, err)
		}
	}
	if name, version, err := azurekeyvault.SplitReference(secretURL + "/" + versionID); err != nil || name != secretURL || version != versionID {
		t.Errorf("SplitReference with version = %q, %q, %v", name, version, err)
	}
	for _, ref := range []string{
		"http://other.vault.azure.net/secrets/key", "https://example.org/secrets/key",
		otherVault + ".example.org/secrets/key", otherVault + "@example.org/secrets/key",
		otherVault + ":443/secrets/key", otherVault + "/deletedsecrets/key", otherVault + "/secrets/",
		secretURL + "%2Fkey", secretURL + "?query", secretURL + "#fragment", secretURL + "/",
		secretURL + "/bad", secretURL + "/" + versionID + "/more", "DB-key/" + versionID,
	} {
		if _, _, err := azurekeyvault.SplitReference(ref); !errors.Is(err, secrets.ErrInvalidName) {
			t.Errorf("SplitReference(%q) error = %v, want ErrInvalidName", ref, err)
		}
	}
}

// vaultTransport routes SDK requests by origin without bypassing the SDK's
// challenge resource verification.
type vaultTransport map[string]*fakeVault

// Do serves one request from the fake vault at the requested origin.
func (v vaultTransport) Do(req *http.Request) (*http.Response, error) {
	f := v[req.URL.Scheme+"://"+req.URL.Host]
	if f == nil {
		return nil, fmt.Errorf("unexpected vault %s", req.URL.Host)
	}
	w := httptest.NewRecorder()
	f.ServeHTTP(w, req)
	resp := w.Result()
	resp.Request = req
	return resp, nil
}

// TestSecretURL exercises the lifecycle in a second vault with a matching local name.
func TestSecretURL(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	home, client := newFakeVault(t, 0)
	other, _ := newFakeVault(t, 0)
	if _, err := azurekeyvault.NewFromClient(client).Get(ctx, secretURL); err == nil || !strings.Contains(err.Error(), "NewFromClient") {
		t.Fatalf("injected client URL error = %v", err)
	}
	s, err := azurekeyvault.NewTestStore(homeVault+"/", fakeCredential{}, &azsecrets.ClientOptions{
		ClientOptions: azcore.ClientOptions{Transport: vaultTransport{homeVault: home, otherVault: other}},
	})
	if err != nil {
		t.Fatal(err)
	}
	versioned := secretURL + "/" + versionID
	_, get := s.Get(ctx, versioned)
	_, getVersion := s.GetVersion(ctx, versioned, versionID)
	_, create := s.Create(ctx, versioned, []byte("one"))
	_, update := s.Update(ctx, versioned, []byte("two"))
	_, list := s.List(ctx, versioned)
	for _, err := range []error{get, getVersion, create, update, list, s.Archive(ctx, versioned), s.Restore(ctx, versioned), s.Destroy(ctx, versioned)} {
		if !errors.Is(err, secrets.ErrInvalidName) {
			t.Errorf("versioned URL error = %v, want ErrInvalidName", err)
		}
	}
	if home.requestCount()+other.requestCount() != 0 {
		t.Fatal("rejecting URLs contacted a vault")
	}
	mustCreate(t, s, "DB-key", "local")
	before := home.requestCount()
	first, err := s.Create(ctx, secretURL, []byte("one"))
	if err != nil || first.Name != secretURL {
		t.Fatalf("Create = %v, %v", first, err)
	}
	second, err := s.Update(ctx, secretURL, []byte("two"))
	if err != nil || second.Name != secretURL || second.Version == first.Version {
		t.Fatalf("Update = %v, %v", second, err)
	}
	old, err := s.GetVersion(ctx, secretURL, first.Version)
	if err != nil || old.Name != secretURL || string(old.Value) != "one" || old.Version != first.Version {
		t.Fatalf("GetVersion = %v, %v", old, err)
	}
	if err := s.Archive(ctx, secretURL); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, secretURL); !errors.Is(err, secrets.ErrArchived) {
		t.Fatalf("Get archived = %v", err)
	}
	archived, err := s.List(ctx, otherVault+"/secrets/")
	if err != nil || len(archived) != 1 || archived[0].Name != secretURL || archived[0].Status != secrets.StatusArchived {
		t.Fatalf("List archived = %v, %v", archived, err)
	}
	if err := s.Restore(ctx, archived[0].Name); err != nil {
		t.Fatal(err)
	}
	mustCreate(t, s, otherVault+"/secrets/unrelated", "skip")
	active, err := s.List(ctx, otherVault+"/secrets/DB-")
	if err != nil || len(active) != 1 || active[0].Name != secretURL || active[0].Status != secrets.StatusActive {
		t.Fatalf("List active = %v, %v", active, err)
	}
	current, err := s.Get(ctx, active[0].Name)
	if err != nil || current.Name != secretURL || string(current.Value) != "two" || current.Version != second.Version {
		t.Fatalf("Get = %v, %v", current, err)
	}
	if err := s.Destroy(ctx, secretURL); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, secretURL); !errors.Is(err, secrets.ErrNotFound) {
		t.Fatalf("Get destroyed = %v", err)
	}
	if home.requestCount() != before {
		t.Fatal("cross-vault operation contacted configured vault")
	}
	localURL := homeVault + "/secrets/DB-key"
	local, err := s.Get(ctx, localURL)
	if err != nil || local.Name != localURL || string(local.Value) != "local" {
		t.Fatalf("Get local = %v, %v", local, err)
	}
	if list, err := s.List(ctx, "DB"); err != nil || len(list) != 1 || list[0].Name != "DB-key" {
		t.Fatalf("List = %v, %v", list, err)
	}
}
