// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

// Package vault provides a secrets.Archiver backed by HashiCorp Vault's KV
// version 2 secrets engine, for the "vault" secrets provider.
//
// A secret named a/b is the KV secret at a/b under the mount path, and its
// "value" field holds its value as text. Binary values are stored as padded
// standard base64, which Get returns as is.
//
// Archive soft-deletes the current version and Restore undeletes it. Older
// versions stay readable with GetVersion while a secret is archived.
// Destroy removes a secret's metadata and every version.
//
// It authenticates with a token, by default from VAULT_TOKEN.
package vault
