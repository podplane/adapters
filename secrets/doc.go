// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

// Package secrets defines the secret store interface that Podplane's
// secrets provider adapters implement, such as awssecretsmanager,
// awsparameterstore, googlesecretmanager, azurekeyvault, openbao and vault.
//
// A Store holds secrets by name, with the lifecycle the Podplane operator
// gives them. Create makes a secret and Update adds a version, which
// GetVersion can read later. Archiving makes a secret unreadable until it's
// restored, and Destroy removes it and its versions for good. Providers that
// can archive implement Archiver. Call Archive and Restore, which report
// ErrArchiveUnsupported and ErrRestoreUnsupported for the others.
//
// Values are UTF-8 text unless written in binary mode. Providers that only
// hold text store binary values as padded standard base64. Read them in
// binary mode to get the original bytes back from every provider.
//
// Each adapter takes its provider's own names, such as /prod/db-password
// for AWS Secrets Manager or prod_db-password for Google Secret Manager,
// and rejects names the provider can't hold. Cloud adapters also accept
// unversioned resource references where supported. A reference can select
// another account, project or vault. Use provider permissions to control
// access. Pass versions separately to GetVersion.
//
// To use one name for a secret whichever provider holds it, wrap a Store
// with WithNameMapping and the adapter's PortableNames. Portable names are one
// or more segments separated by "/", such as
// "prod-cluster/payments/api/db-password", each made of lowercase letters,
// digits and hyphens. ValidateName gives the exact rules. A portable name
// is the operator's key path, prefix/namespace/binding/key, without the
// leading slash its AWS paths have, and each adapter's PortableNames maps
// it the same way the Podplane operator does. Invalid names are rejected,
// never converted. docs/secrets.md explains each rule.
//
// Failures that callers handle are reported as errors that match the
// package's Err values with errors.Is, whichever provider returned them.
package secrets
