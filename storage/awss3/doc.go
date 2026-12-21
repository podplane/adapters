// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

// Package awss3 provides a storage.Bucket backed by Amazon S3, for the
// "aws-s3" object storage provider. It also works with S3-compatible stores
// that support conditional writes, such as SeaweedFS: set Config.Endpoint
// and Config.PathStyle, and run storage.CheckConditionalWrites at startup if
// you rely on conditions.
//
// Versions are ETags in S3's quoted form, such as "\"9b2cf535f27731c9\"",
// even from stores that leave some unquoted.
//
// Put sends objects of known size up to 5 GiB, and of unknown size under
// 16 MiB, in one PutObject request. Larger objects take a multipart upload,
// holding one part in memory at a time: 16 MiB parts, or larger ones for
// objects of known size over 156 GiB. That limits objects of unknown size to
// 10,000 parts, about 156 GiB. A failed multipart upload is aborted; if the
// abort fails too, its parts stay until a lifecycle rule removes them.
//
// Config's storage class and encryption apply to every Put and Copy. Copy
// sends one CopyObject request, so its source is limited to 5 GiB.
//
// Conditional writes aren't retried: if one's response is lost, a retry
// would fail its own condition. When a conditional Put, Copy or Delete
// returns an error other than storage.ErrPreconditionFailed, the write may
// or may not have happened.
package awss3
