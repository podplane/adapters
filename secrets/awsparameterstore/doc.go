// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

// Package awsparameterstore provides a secrets.Store backed by AWS Systems
// Manager Parameter Store, for the "aws-parameter-store" secrets provider.
//
// Get and GetVersion accept a name or a full parameter ARN, using its region
// for that request. Writes require parameter names. SplitReference separates
// an optional version or label from a configured name or ARN.
// List accepts a plain prefix or an ARN prefix ending at or after parameter/.
// An ARN prefix returns full ARNs, including matching shared parameters.
// Parameter Store treats /a and a as the same parameter. PortableNames maps
// a secret named a/b to /a/b, as the Podplane operator names them.
//
// Secrets are SecureString parameters, encrypted with the account's
// default key for Parameter Store unless Config.KMSKeyID names another.
// Parameter Store only holds text, so binary values are stored as padded
// standard base64, which binary reads decode. Values can't be empty.
// GetVersion accepts a parameter version number or a label.
//
// Parameter Store can't archive, so Store isn't a secrets.Archiver, and
// secrets.Archive returns secrets.ErrArchiveUnsupported. Destroy deletes a
// parameter and its history.
package awsparameterstore
