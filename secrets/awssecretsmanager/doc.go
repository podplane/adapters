// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

// Package awssecretsmanager provides a secrets.Archiver backed by AWS
// Secrets Manager, for the "aws-secrets-manager" secrets provider.
//
// Names are Secrets Manager names. PortableNames maps a secret named a/b to
// /a/b, as the Podplane operator names them.
//
// Text is stored as SecretString and binary values as SecretBinary.
// Versions are Secrets Manager version IDs.
//
// Archive schedules a secret for deletion after Config.RecoveryWindowDays,
// 30 by default, and Restore cancels that. Until the window ends, the
// secret is archived and its name can't be reused. Destroy deletes a secret
// immediately, archived or not.
package awssecretsmanager
