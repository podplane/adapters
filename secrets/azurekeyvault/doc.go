// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

// Package azurekeyvault provides a secrets.Archiver backed by Azure Key
// Vault, for the "azure-key-vault" secrets provider.
//
// A plain name addresses the configured vault. New also accepts secret
// URLs in Azure public, US Government and China clouds. An unversioned
// URL such as https://other.vault.azure.net/secrets/db addresses that vault
// with the same credentials. Reads and writes return the name as supplied.
// List returns plain names from the configured vault for a plain prefix,
// or full URLs for a secret URL prefix. NewFromClient only accepts plain
// names because the SDK doesn't expose the vault URL.
// Use SplitReference to separate a configuration URL's optional version
// before calling GetVersion. Store operations reject versioned URLs.
//
// PortableNames maps a secret named a/b to a--b,
// because Key Vault names can't contain "/", and rejects names longer than
// Key Vault's 127 characters once mapped. Key Vault ignores case in names,
// so a secret another tool named A--B blocks creating a/b, though the
// mapped store's List skips it.
//
// Key Vault only holds text, so binary values are stored as padded standard
// base64, which binary reads decode. Versions are Key Vault version IDs.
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
