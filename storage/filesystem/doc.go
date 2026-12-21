// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

// Package filesystem provides a storage.Bucket backed by a local directory,
// for the "filesystem" object storage provider. It suits development,
// single-node deployments and local caches. It runs on Unix systems only.
//
// Every write goes to a temporary file that's synced and then renamed into
// place, so readers see an object whole or not at all. Writes and deletes
// hold a lock on the whole directory while they check their conditions and
// publish, so conditional writes are safe across processes that share the
// directory, though not over network file systems whose locks don't work.
//
// Versions are random, so every write makes a new one, even of the same
// content. Each object is a file holding a one-line header, with its version,
// content type and metadata, followed by its data. Keys are escaped into file
// names, so any key works, but on a case-insensitive file system, such as
// macOS's default, keys that differ only in case are the same object. Files
// and directories are readable only by their owner.
package filesystem
