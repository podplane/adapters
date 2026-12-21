// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

// Package coordination defines the coordination store interface that
// Podplane's coordination provider adapters implement, such as awsdynamodb
// and googlefirestore, and FromBucket, which keeps records in object
// storage.
//
// A Store holds small records, each a key, a value and a Version. A Put can
// require the record's version to still be one the caller read, or the
// record not to exist, and the store applies it atomically or rejects it
// with ErrPreconditionFailed - effectively a compare-and-swap register, which
// leases, locks and leader election are built from.
//
// Keys are 1 to MaxKeyLength bytes of UTF-8 and may contain "/", with each
// "/"-separated segment at most MaxSegmentLength bytes, so they fit in the
// file names of object stores such as the filesystem provider. Values are
// up to MaxValueLength bytes and may be empty or binary. Every Store rejects
// anything outside these limits, which ValidateKey and ValidateValue check,
// so code that works on one provider works on all of them.
//
// A write with a new value always makes a new version, and a version never
// matches again after its record is deleted and written with a new value.
// DynamoDB and Firestore change the version on every write, but on
// FromBucket over S3 rewriting the same value can keep the same version, as
// storage.Version documents.
package coordination
