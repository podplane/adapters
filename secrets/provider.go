// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package secrets

import (
	"fmt"
	"strings"
)

// Provider is a secrets provider's slug, as used in configuration. Its
// adapter package's name is the slug without hyphens.
type Provider string

const (
	// AWSSecretsManager is AWS Secrets Manager, through the
	// awssecretsmanager package.
	AWSSecretsManager Provider = "aws-secrets-manager"
	// AWSParameterStore is AWS Systems Manager Parameter Store, through the
	// awsparameterstore package.
	AWSParameterStore Provider = "aws-parameter-store"
	// GoogleSecretManager is Google Cloud Secret Manager, through the
	// googlesecretmanager package.
	GoogleSecretManager Provider = "google-secret-manager"
	// AzureKeyVault is Azure Key Vault, through the azurekeyvault package.
	AzureKeyVault Provider = "azure-key-vault"
	// OpenBao is OpenBao's KV version 2 secrets engine, through the openbao
	// package.
	OpenBao Provider = "openbao"
	// Vault is HashiCorp Vault's KV version 2 secrets engine, through the
	// vault package.
	Vault Provider = "vault"
)

// Providers returns every secrets provider.
func Providers() []Provider {
	return []Provider{AWSSecretsManager, AWSParameterStore, GoogleSecretManager, AzureKeyVault, OpenBao, Vault}
}

// ParseProvider returns the secrets provider whose slug is s. It rejects
// slugs from other categories, such as object storage providers.
func ParseProvider(s string) (Provider, error) {
	for _, p := range Providers() {
		if string(p) == s {
			return p, nil
		}
	}
	valid := make([]string, 0, len(Providers()))
	for _, p := range Providers() {
		valid = append(valid, string(p))
	}
	return "", fmt.Errorf("unknown secrets provider %q, expected one of: %s", s, strings.Join(valid, ", "))
}
