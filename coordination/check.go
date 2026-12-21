// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package coordination

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
)

// ErrConditionalWritesUnsupported means a store accepted a write whose
// IfMatch or IfNotExist condition didn't hold. Some S3-compatible stores
// behind FromBucket accept the conditions and ignore them.
var ErrConditionalWritesUnsupported = errors.New("store doesn't enforce conditional writes")

// Check checks that s enforces PutOptions' conditions, using a probe record
// at key that it creates if needed and never deletes. A write with the
// probe's current version must succeed, and a write with a stale version
// and a create of the existing probe must both fail. It returns an error
// wrapping ErrConditionalWritesUnsupported if they don't.
//
// Run it once at startup before relying on a store for leases or leader
// election, especially one from FromBucket. It takes 4 to 8 requests and is
// safe to run concurrently, including against the same key. It can't prove
// the conditions are applied atomically.
func Check(ctx context.Context, s Store, key string) error {
	r, err := s.Get(ctx, key)
	if errors.Is(err, ErrNotFound) {
		// Another checker may create it first.
		if _, err := s.Put(ctx, key, []byte(rand.Text()), PutOptions{IfNotExist: true}); err != nil && !errors.Is(err, ErrPreconditionFailed) {
			return fmt.Errorf("creating %s: %w", key, err)
		}
		r, err = s.Get(ctx, key)
		if errors.Is(err, ErrNotFound) {
			return fmt.Errorf("%w: it reported a create as successful but didn't store the record", ErrConditionalWritesUnsupported)
		}
	}
	if err != nil {
		return fmt.Errorf("reading %s: %w", key, err)
	}

	// A write with the current version must succeed. If another checker
	// changed the probe since we read it, read it again and retry. Every
	// write has a new value, so every write makes a new version.
	stale := r.Version
	const attempts = 5
	for i := 0; ; i++ {
		if i == attempts {
			return fmt.Errorf("writing %s with the version Get returned failed %d times: check the store passes versions through unchanged", key, attempts)
		}
		_, err := s.Put(ctx, key, []byte(rand.Text()), PutOptions{IfMatch: stale})
		if err == nil {
			break
		}
		if !errors.Is(err, ErrPreconditionFailed) {
			return fmt.Errorf("writing %s with its version: %w", key, err)
		}
		if r, err = s.Get(ctx, key); err != nil {
			return fmt.Errorf("reading %s: %w", key, err)
		}
		stale = r.Version
	}

	// These must fail whatever other checkers are doing: nothing deletes the
	// probe, and nothing can bring back its stale version.
	switch _, err := s.Put(ctx, key, []byte(rand.Text()), PutOptions{IfMatch: stale}); {
	case err == nil:
		return fmt.Errorf("%w: it accepted a write with a stale version", ErrConditionalWritesUnsupported)
	case !errors.Is(err, ErrPreconditionFailed):
		return fmt.Errorf("writing %s with a stale version: %w", key, err)
	}
	switch _, err := s.Put(ctx, key, []byte(rand.Text()), PutOptions{IfNotExist: true}); {
	case err == nil:
		return fmt.Errorf("%w: it accepted a create of a record that already exists", ErrConditionalWritesUnsupported)
	case !errors.Is(err, ErrPreconditionFailed):
		return fmt.Errorf("creating %s when it exists: %w", key, err)
	}
	return nil
}
