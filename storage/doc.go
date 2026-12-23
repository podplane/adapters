// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

// Package storage defines the object storage interface that Podplane's
// storage provider adapters implement, such as awss3 and googlecloudstorage.
//
// A Bucket stores objects by key. Every object has a Version, an opaque token
// that changes whenever the object does: the ETag on S3, and the generation on
// Google Cloud Storage. Pass a Version back with IfMatch to write only if
// nobody else has, which is how callers build compare-and-swap, leases and
// leader election on object storage. Check that a bucket really enforces
// these conditions with CheckConditionalWrites.
//
// Versions are safe to hand to HTTP clients as entity tags through ETag, and
// every adapter accepts the quoted form back.
//
// Methods take options such as Range, Metadata, IfMatch and Limit. When
// two options set the same thing, the later one wins.
//
// Put streams its body, and takes -1 as the size of a body whose length is
// unknown. Objects can carry custom metadata, which ValidateMetadata limits
// to what every provider stores unchanged. WithPrefix keeps a caller's
// objects under a key prefix, such as one per tenant.
//
// Server-side copy and batch deletes aren't available on every provider. Use
// Copy and DeleteBatch, which use the provider's own support where it exists
// and fall back to the Bucket methods where it doesn't. Supports reports which
// a bucket has.
//
// Failures that callers handle are reported as errors that match
// ErrNotFound, ErrBucketNotFound, ErrPreconditionFailed, ErrConflict,
// ErrInvalidRange or ErrInvalidMetadata with errors.Is, whichever provider
// returned them. ErrNotFound and ErrBucketNotFound also match fs.ErrNotExist.
package storage
