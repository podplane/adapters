// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

// Package awssecretsmanager provides a secrets.Archiver backed by AWS
// Secrets Manager, for the "aws-secrets-manager" secrets provider.
//
// Create requires a name. All operations on an existing secret also accept
// a complete Secrets Manager ARN and use its region for that request.
// List accepts a plain prefix or an ARN prefix ending at or after secret:.
// An ARN prefix returns full ARNs in that region, limited to the caller's
// account and filtered by the supplied prefix.
// PortableNames maps a secret named a/b to /a/b, as the Podplane operator
// names them.
//
// Text is stored as SecretString and binary values as SecretBinary.
// Versions are Secrets Manager version IDs.
//
// Archive schedules a secret for deletion after Config.RecoveryWindowDays,
// 30 by default, and Restore cancels that. Until the window ends, the
// secret is archived and its name can't be reused. Destroy deletes a secret
// immediately, archived or not.
package awssecretsmanager
