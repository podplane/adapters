// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package vault_test

import (
	"testing"

	"github.com/podplane/adapters/internal/e2e"
	"github.com/podplane/adapters/secrets/secretstest"
	"github.com/podplane/adapters/secrets/vault"
)

// TestE2E runs against OpenBao, whose KV version 2 API is Vault's, because
// Vault's licence doesn't suit installing it in CI.
func TestE2E(t *testing.T) {
	e2e.Require(t)
	address, token := e2e.OpenBao(t)
	t.Setenv("VAULT_ADDR", address)
	t.Setenv("VAULT_TOKEN", token)
	s, err := vault.New(vault.Config{})
	if err != nil {
		t.Fatal(err)
	}
	secretstest.Run(t, s, vault.PortableNames, secretstest.Options{Base64Binary: true})
}
