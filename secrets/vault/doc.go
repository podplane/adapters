// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

// Package vault provides a secrets.Archiver backed by HashiCorp Vault's KV
// version 2 secrets engine, for the "vault" secrets provider.
//
// Names are KV paths under the mount path, such as a/b, and each secret's
// "value" field holds its value as text. PortableNames maps secret names to
// the same paths. Binary values are stored as padded standard base64,
// which binary reads decode.
//
// Archive soft-deletes the current version and Restore undeletes it. Older
// versions stay readable with GetVersion while a secret is archived.
// Destroy removes a secret's metadata and every version.
//
// It authenticates with a token, by default from VAULT_TOKEN.
package vault
