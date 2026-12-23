// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package coordination

import (
	"context"
	"errors"
	"fmt"

	"github.com/podplane/adapters/storage"
)

// FromBucket returns a Store that keeps each record as an object in b: the
// record with key "leader" is the object with key "leader". Its versions are
// the objects' versions. To keep records apart from a shared bucket's other
// objects, wrap b with storage.WithPrefix first.
//
// It doesn't check that b enforces conditional writes, which some
// S3-compatible stores ignore: run Check once at startup.
func FromBucket(b storage.Bucket) Store {
	return bucketStore{b}
}

// bucketStore is a Store backed by a storage.Bucket. The bucket's errors
// already name the operation and key, so it adds only this package's
// sentinels to them.
type bucketStore struct {
	b storage.Bucket
}

// Get returns a record's current version.
func (s bucketStore) Get(ctx context.Context, key string) (Record, error) {
	if err := ValidateKey(key); err != nil {
		return Record{}, fmt.Errorf("get: %w", err)
	}
	data, info, err := storage.ReadAll(ctx, s.b, key)
	if errors.Is(err, storage.ErrNotFound) {
		return Record{}, fmt.Errorf("%w: %w", ErrNotFound, err)
	}
	if err != nil {
		return Record{}, err
	}
	return Record{Key: key, Value: data, Version: Version(info.Version)}, nil
}

// Put writes a record. A storage.ErrConflict from the bucket is reported as
// ErrPreconditionFailed, and still matches storage.ErrConflict.
func (s bucketStore) Put(ctx context.Context, key string, value []byte, options ...PutOption) (RecordInfo, error) {
	opts := NewPutOptions(options...)
	if err := ValidatePut(key, value, opts); err != nil {
		return RecordInfo{}, fmt.Errorf("put: %w", err)
	}
	var cond []storage.PutOption
	if opts.IfMatch != "" {
		cond = append(cond, storage.IfMatch(storage.Version(opts.IfMatch)))
	}
	if opts.IfNotExist {
		cond = append(cond, storage.IfNotExist())
	}
	info, err := storage.PutBytes(ctx, s.b, key, value, cond...)
	if errors.Is(err, storage.ErrPreconditionFailed) || errors.Is(err, storage.ErrConflict) {
		return RecordInfo{}, fmt.Errorf("%w: %w", ErrPreconditionFailed, err)
	}
	if err != nil {
		return RecordInfo{}, err
	}
	return RecordInfo{Key: key, Version: Version(info.Version)}, nil
}

// Delete deletes a record.
func (s bucketStore) Delete(ctx context.Context, key string) error {
	if err := ValidateKey(key); err != nil {
		return fmt.Errorf("delete: %w", err)
	}
	return s.b.Delete(ctx, key)
}
