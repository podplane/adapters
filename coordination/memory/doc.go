// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

// Package memory provides an in-memory coordination.Store for tests. It
// enforces conditions atomically, so it can test leases and leader
// election, and every write makes a new version.
package memory
