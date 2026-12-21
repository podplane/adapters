// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

//go:build !unix

package filesystem

import (
	"errors"
	"fmt"
)

// lock fails: locking needs flock, which only Unix systems have.
func lock(string, bool) (func(), error) {
	return nil, fmt.Errorf("filesystem: locking: %w", errors.ErrUnsupported)
}
