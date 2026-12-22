// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

// Package googlecloudstorage provides a storage.Bucket backed by Google
// Cloud Storage, for the "google-cloud-storage" object storage provider.
//
// Versions are object generations, which change on every write, even of
// the same content. Batch deletes aren't supported natively, so
// storage.DeleteBatch deletes objects one at a time.
//
// Put sends objects of known size up to 16 MiB in one request, and others
// as a resumable upload in 16 MiB chunks. Get reads objects as stored, so a
// gzip-encoded object isn't decompressed. Get returns an error for a
// gzip-encoded object that Cloud Storage would only serve decompressed: any
// such object when the client is built with gcs.WithJSONReads, and one whose
// content type is itself gzip, such as application/gzip, on any client.
// Config's storage class and KMS key apply to every Put and Copy.
//
// Conditional writes aren't retried: if one's response is lost, a retry
// would fail its own condition. When a conditional Put, Copy or Delete
// returns an error other than storage.ErrPreconditionFailed, the write may
// or may not have happened.
package googlecloudstorage
