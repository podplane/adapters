// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

// Package e2e starts the local servers the adapters' end-to-end tests run
// against: SeaweedFS for S3, OpenBao for KV, and Floci's AWS, Google Cloud
// and Azure emulators for the rest. Each test gets its own servers on free
// loopback ports, which it stops when it ends.
//
// End-to-end tests only run when ADAPTERS_E2E=1 is set; use make e2e. They
// need weed and bao on PATH, which make setup installs, and Docker or Podman
// for Floci.
package e2e
