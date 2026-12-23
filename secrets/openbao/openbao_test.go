// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package openbao_test

import (
	"testing"

	"github.com/podplane/adapters/internal/e2e"
	"github.com/podplane/adapters/secrets/openbao"
	"github.com/podplane/adapters/secrets/secretstest"
)

// TestE2E runs the conformance tests against an OpenBao dev server.
func TestE2E(t *testing.T) {
	e2e.Require(t)
	address, token := e2e.OpenBao(t)
	s, err := openbao.New(openbao.Config{Address: address, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	secretstest.Run(t, s, openbao.PortableNames, secretstest.Options{Base64Binary: true})
}

// TestEnvironmentDefaults checks New reads BAO_ADDR and BAO_TOKEN.
func TestEnvironmentDefaults(t *testing.T) {
	e2e.Require(t)
	address, token := e2e.OpenBao(t)
	t.Setenv("BAO_ADDR", address)
	t.Setenv("BAO_TOKEN", token)
	s, err := openbao.New(openbao.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.List(t.Context(), ""); err != nil {
		t.Errorf("List with BAO_ADDR and BAO_TOKEN: %v", err)
	}
}
