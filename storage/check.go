// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package storage

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
)

// ErrConditionalWritesUnsupported means a bucket accepted a write whose
// IfMatch or IfNotExist condition didn't hold. Some S3-compatible stores
// accept the headers and ignore them.
var ErrConditionalWritesUnsupported = errors.New("bucket doesn't enforce conditional writes")

// CheckConditionalWrites checks that b enforces PutOptions' conditions,
// using a probe object at key that it creates if needed and never deletes.
// A write with the probe's current version must succeed, and a write with a
// stale version and a create of the existing probe must both fail. It
// returns an error wrapping ErrConditionalWritesUnsupported if they don't.
//
// It takes 4 to 8 requests and is safe to run concurrently, including
// against the same key. It can't prove the conditions are applied
// atomically.
func CheckConditionalWrites(ctx context.Context, b Bucket, key string) error {
	info, err := b.Head(ctx, key)
	if errors.Is(err, ErrNotFound) {
		// Another checker may create it first.
		if _, err := PutBytes(ctx, b, key, []byte(rand.Text()), PutOptions{IfNotExist: true}); err != nil && !errors.Is(err, ErrPreconditionFailed) {
			return fmt.Errorf("creating %s: %w", key, err)
		}
		info, err = b.Head(ctx, key)
		if errors.Is(err, ErrNotFound) {
			return fmt.Errorf("%w: it reported a create as successful but didn't store the object", ErrConditionalWritesUnsupported)
		}
	}
	if err != nil {
		return fmt.Errorf("reading %s: %w", key, err)
	}

	// A write with the current version must succeed. If another checker
	// changed the probe since we read it, read it again and retry. Every
	// write has new content, so every write makes a new version.
	stale := info.Version
	const attempts = 5
	for i := 0; ; i++ {
		if i == attempts {
			return fmt.Errorf("writing %s with the version Head returned failed %d times: check the adapter passes versions through unchanged", key, attempts)
		}
		_, err := PutBytes(ctx, b, key, []byte(rand.Text()), PutOptions{IfMatch: stale})
		if err == nil {
			break
		}
		if !isConditionFailure(err) {
			return fmt.Errorf("writing %s with its version: %w", key, err)
		}
		if info, err = b.Head(ctx, key); err != nil {
			return fmt.Errorf("reading %s: %w", key, err)
		}
		stale = info.Version
	}

	// These must fail whatever other checkers are doing: nothing deletes the
	// probe, and nothing can bring back its stale version.
	switch _, err := PutBytes(ctx, b, key, []byte(rand.Text()), PutOptions{IfMatch: stale}); {
	case err == nil:
		return fmt.Errorf("%w: it accepted a write with a stale version (If-Match ignored)", ErrConditionalWritesUnsupported)
	case !isConditionFailure(err):
		return fmt.Errorf("writing %s with a stale version: %w", key, err)
	}
	switch _, err := PutBytes(ctx, b, key, []byte(rand.Text()), PutOptions{IfNotExist: true}); {
	case err == nil:
		return fmt.Errorf("%w: it accepted a create of an object that already exists (If-None-Match ignored)", ErrConditionalWritesUnsupported)
	case !isConditionFailure(err):
		return fmt.Errorf("creating %s when it exists: %w", key, err)
	}
	return nil
}

// isConditionFailure reports whether err means a conditional write didn't
// happen because of its condition.
func isConditionFailure(err error) bool {
	return errors.Is(err, ErrPreconditionFailed) || errors.Is(err, ErrConflict)
}
