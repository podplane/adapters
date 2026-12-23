// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

// Package googlesecretmanager provides a secrets.Archiver backed by Google
// Cloud Secret Manager, for the "google-secret-manager" secrets provider.
//
// Names are secret IDs in the configured project or location.
// PortableNames maps a secret named a/b to a_b, as the Podplane operator
// names them, because IDs can't contain "/".
//
// Secrets are global with automatic replication, or regional when
// Config.Location is set. Versions are version numbers. Values can be any
// bytes, so binary values are stored as given. Writes send a CRC32C
// checksum, and reads check the one Secret Manager returns.
//
// Archive disables every enabled version, and Restore enables only the
// latest. Destroy only destroys an archived secret, and returns
// secrets.ErrActive otherwise, so archive a secret first. It destroys every
// version, then deletes the secret, checking etags as it goes.
//
// Secret Manager creates a secret and its first version in separate
// requests. If adding the first version fails, Create deletes the secret
// it made, so a retry starts again. A process that exits between the two
// requests still leaves a secret with no versions. Get, Update and List
// treat it as missing, Create reports it as existing, and Destroy refuses
// it, because its creator may still be adding a version. Once its writers
// have stopped, delete it with gcloud or the console.
package googlesecretmanager
