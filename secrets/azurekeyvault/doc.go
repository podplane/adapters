// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

// Package azurekeyvault provides a secrets.Archiver backed by Azure Key
// Vault, for the "azure-key-vault" secrets provider.
//
// A secret named a/b is the Key Vault secret a--b, because names can't
// contain "/". Key Vault names have at most 127 characters, so longer
// names are rejected with secrets.ErrInvalidName. Key Vault ignores case
// in names, so a secret another tool named A--B blocks creating a/b, though
// List skips it.
//
// Key Vault only holds text, so binary values are stored as padded standard
// base64, which Get returns as is. Versions are Key Vault version IDs.
//
// Archive deletes a secret, which Key Vault keeps until the vault's
// retention period ends, and Restore recovers it. Until then, the secret is
// archived and its name can't be reused. Destroy deletes a secret if it's
// active, then purges it, which needs the purge permission and a vault
// without purge protection. Key Vault finishes these a few seconds after
// they're requested, so each method waits until it has.
//
// Key Vault can't write a secret only if it doesn't exist, so Create checks
// first. Concurrent creates of one secret can all succeed, each adding a
// version, and the last one's value is current.
package azurekeyvault
