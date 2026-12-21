// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

// Package memory provides an in-memory storage.Bucket for tests. It enforces
// conditional writes atomically, so it can test compare-and-swap code, and
// it supports server-side copy and batch deletes.
package memory
