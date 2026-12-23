// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package azurekeyvault_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/podplane/adapters/secrets"
	"github.com/podplane/adapters/secrets/azurekeyvault"
)

// lag is how many requests the fake's deletes, recoveries and purges take
// to finish. It's more than any one method makes, so each test fails if
// the Store doesn't wait.
const lag = 4

// TestArchiveWaits checks an archived secret reads as archived as soon as
// Archive returns, though Key Vault finishes deleting it later.
func TestArchiveWaits(t *testing.T) {
	t.Parallel()
	_, client := newFakeVault(t, lag)
	s := azurekeyvault.NewFromClient(client)
	mustCreate(t, s, "app-key", "v")
	if err := s.Archive(t.Context(), "app-key"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(t.Context(), "app-key"); !errors.Is(err, secrets.ErrArchived) {
		t.Errorf("Get right after Archive returned %v, want ErrArchived", err)
	}
	if err := s.Archive(t.Context(), "app-key"); err != nil {
		t.Errorf("archiving an archived secret returned %v, want nil", err)
	}
}

// TestRestoreWaits checks a restored secret can be read as soon as Restore
// returns, though Key Vault finishes recovering it later.
func TestRestoreWaits(t *testing.T) {
	t.Parallel()
	_, client := newFakeVault(t, lag)
	s := azurekeyvault.NewFromClient(client)
	mustCreate(t, s, "app-key", "v")
	if err := s.Archive(t.Context(), "app-key"); err != nil {
		t.Fatal(err)
	}
	if err := s.Restore(t.Context(), "app-key"); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Get(t.Context(), "app-key"); err != nil || string(got.Value) != "v" {
		t.Errorf("Get right after Restore returned %q, %v, want %q", got.Value, err, "v")
	}
}

// TestCreateAfterDestroy checks Create succeeds right after Destroy, though
// Key Vault refuses to write the name until it finishes purging.
func TestCreateAfterDestroy(t *testing.T) {
	t.Parallel()
	f, client := newFakeVault(t, lag)
	s := azurekeyvault.NewFromClient(client)
	mustCreate(t, s, "app-key", "old")
	if err := s.Destroy(t.Context(), "app-key"); err != nil {
		t.Fatal(err)
	}
	mustCreate(t, s, "app-key", "new")
	if got, err := s.Get(t.Context(), "app-key"); err != nil || string(got.Value) != "new" {
		t.Errorf("Get after creating it again returned %q, %v, want %q", got.Value, err, "new")
	}
	if f.locked(func() bool { return f.conflicts == 0 }) {
		t.Error("Key Vault never refused a write while purging, so the test didn't check Create retries")
	}
	if err := s.Destroy(t.Context(), "app-key"); err != nil {
		t.Fatal(err)
	}
	if err := s.Destroy(t.Context(), "app-key"); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("destroying a destroyed secret returned %v, want ErrNotFound", err)
	}
}

// TestCreateArchivedRace checks Create reports a secret archived between
// its check and its write as archived.
func TestCreateArchivedRace(t *testing.T) {
	t.Parallel()
	f, client := newFakeVault(t, 0)
	s := azurekeyvault.NewFromClient(client)
	f.beforeSet = func(f *fakeVault, name string) {
		f.deleted[name] = []fakeVersion{{id: strings.Repeat("0", 32), value: "theirs"}}
	}
	if _, err := s.Create(t.Context(), "app-key", []byte("ours"), secrets.WriteOptions{}); !errors.Is(err, secrets.ErrArchived) {
		t.Errorf("Create returned %v, want ErrArchived", err)
	}
}

// TestNames checks the Store takes Key Vault names, rejecting invalid ones
// before any request, and that List returns every Key Vault name except
// those of secrets that back certificates.
func TestNames(t *testing.T) {
	t.Parallel()
	f, client := newFakeVault(t, 0)
	s := azurekeyvault.NewFromClient(client)
	fits := strings.Repeat("a", 127)
	mustCreate(t, s, fits, "v")
	before := f.requestCount()
	for _, name := range []string{"", fits + "a", "under_score", "a/b", "dot.name"} {
		if _, err := s.Create(t.Context(), name, []byte("v"), secrets.WriteOptions{}); !errors.Is(err, secrets.ErrInvalidName) {
			t.Errorf("Create(%q) returned %v, want ErrInvalidName", name, err)
		}
	}
	if n := f.requestCount() - before; n != 0 {
		t.Errorf("rejecting invalid names made %d requests, want none", n)
	}

	f.locked(func() bool {
		for _, other := range []string{"Other-Tool", "a---b", "certificate"} {
			f.active[other] = []fakeVersion{{id: strings.Repeat("0", 32)}}
		}
		f.managed["certificate"] = true
		return true
	})
	got, err := s.List(t.Context(), "")
	if want := []string{"Other-Tool", "a---b", fits}; err != nil || !slices.Equal(names(got), want) {
		t.Errorf("List returned %v, %v, want %q", got, err, want)
	}
}

// TestPortableNames checks secret names map to Key Vault names with "--"
// for "/", and that names too long for Key Vault once mapped are invalid.
func TestPortableNames(t *testing.T) {
	t.Parallel()
	if got, err := azurekeyvault.PortableNames.ProviderName("prod/payments/db-password"); err != nil || got != "prod--payments--db-password" {
		t.Errorf("ProviderName returned %q, %v, want prod--payments--db-password", got, err)
	}
	// 63 + 2 + 62 characters fits Key Vault's 127; one more doesn't.
	fits := strings.Repeat("a", 63) + "/" + strings.Repeat("b", 62)
	if _, err := azurekeyvault.PortableNames.ProviderName(fits); err != nil {
		t.Errorf("ProviderName of a name that maps to 127 characters returned %v", err)
	}
	if _, err := azurekeyvault.PortableNames.ProviderName(fits + "b"); !errors.Is(err, secrets.ErrInvalidName) {
		t.Errorf("ProviderName of a name that maps to 128 characters returned %v, want ErrInvalidName", err)
	}
}

// TestGetVersionMalformed checks versions that aren't Key Vault version
// IDs are missing, without a request that could read another version.
func TestGetVersionMalformed(t *testing.T) {
	t.Parallel()
	f, client := newFakeVault(t, 0)
	s := azurekeyvault.NewFromClient(client)
	mustCreate(t, s, "app-key", "v")
	before := f.requestCount()
	for _, version := range []string{"", "1", strings.Repeat("A", 32), strings.Repeat("0", 31) + "/"} {
		if _, err := s.GetVersion(t.Context(), "app-key", version); !errors.Is(err, secrets.ErrNotFound) {
			t.Errorf("GetVersion(%q) returned %v, want ErrNotFound", version, err)
		}
	}
	if n := f.requestCount() - before; n != 0 {
		t.Errorf("rejecting malformed versions made %d requests, want none", n)
	}
}

// mustCreate creates a secret holding text.
func mustCreate(t *testing.T, s *azurekeyvault.Store, name, value string) {
	t.Helper()
	if _, err := s.Create(t.Context(), name, []byte(value), secrets.WriteOptions{}); err != nil {
		t.Fatalf("Create(%q): %v", name, err)
	}
}

// names returns the names of entries.
func names(entries []secrets.Entry) []string {
	var names []string
	for _, e := range entries {
		names = append(names, e.Name)
	}
	return names
}
