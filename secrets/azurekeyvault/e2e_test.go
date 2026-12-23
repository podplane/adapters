// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package azurekeyvault_test

import (
	"context"
	"net/http"
	"os"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/security/keyvault/azsecrets"

	"github.com/podplane/adapters/internal/e2e"
	"github.com/podplane/adapters/secrets"
	"github.com/podplane/adapters/secrets/azurekeyvault"
	"github.com/podplane/adapters/secrets/secretstest"
)

// options describes Key Vault to the conformance tests.
var options = secretstest.Options{Base64Binary: true, NonAtomicCreate: true}

// TestFloci runs the secrets conformance tests against Floci's Azure
// emulator.
func TestFloci(t *testing.T) {
	e2e.Require(t)
	addr := e2e.FlociAzure(t)
	// Key Vault clients only send tokens over HTTPS, so ask for HTTPS and
	// send plain HTTP, as Floci's docs show.
	client, err := azsecrets.NewClient("https://"+addr+"/devstoreaccount1-keyvault", fakeCredential{}, &azsecrets.ClientOptions{
		ClientOptions:                        azcore.ClientOptions{Transport: plainHTTP{}},
		DisableChallengeResourceVerification: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	s := azurekeyvault.NewFromClient(client)
	secretstest.Run(t, s, azurekeyvault.PortableNames, options)
	t.Run("RestoreUntil", func(t *testing.T) { testRestoreUntil(t, s) })
}

// plainHTTP sends requests over plain HTTP, whatever their URL's scheme.
type plainHTTP struct{}

// Do sends req with an http URL.
func (plainHTTP) Do(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.URL.Scheme = "http"
	return http.DefaultClient.Do(req)
}

// testRestoreUntil checks List reports when an archived secret will be
// purged.
func testRestoreUntil(t *testing.T, s *azurekeyvault.Store) {
	const name = "restore-until-secret"
	mustCreate(t, s, name, "v")
	t.Cleanup(func() { _ = s.Destroy(context.Background(), name) })
	if err := s.Archive(t.Context(), name); err != nil {
		t.Fatal(err)
	}
	got, err := s.List(t.Context(), "restore-until-")
	if err != nil || len(got) != 1 || got[0].Status != secrets.StatusArchived || got[0].RestoreUntil.IsZero() {
		t.Fatalf("List returned %v, %v, want %s archived with a restore deadline", got, err, name)
	}
}

// TestAzure runs the secrets conformance tests against the Key Vault at
// ADAPTERS_E2E_AZURE_VAULT_URL, with Azure's default credentials. The vault
// mustn't have purge protection, so the secrets it creates can be purged.
func TestAzure(t *testing.T) {
	e2e.Require(t)
	url := os.Getenv("ADAPTERS_E2E_AZURE_VAULT_URL")
	if url == "" {
		t.Skip("set ADAPTERS_E2E_AZURE_VAULT_URL to run against Azure Key Vault")
	}
	s, err := azurekeyvault.New(t.Context(), azurekeyvault.Config{VaultURL: url})
	if err != nil {
		t.Fatal(err)
	}
	secretstest.Run(t, s, azurekeyvault.PortableNames, options)
}

// TestNewRequiresVaultURL checks New refuses a Config without a vault URL.
func TestNewRequiresVaultURL(t *testing.T) {
	t.Parallel()
	if _, err := azurekeyvault.New(t.Context(), azurekeyvault.Config{}); err == nil {
		t.Error("New accepted a Config without a vault URL")
	}
}
