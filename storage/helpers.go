// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package storage

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"iter"
	"slices"
)

// Feature is an optional capability a Bucket may support natively.
type Feature int

const (
	// FeatureCopy is server-side copy, through Copier.
	FeatureCopy Feature = iota + 1
	// FeatureDeleteBatch is deleting many objects per request, through
	// BatchDeleter.
	FeatureDeleteBatch
)

// Supports reports whether b supports f natively. Copy and DeleteBatch
// work either way, so use it only to choose between strategies.
func Supports(b Bucket, f Feature) bool {
	switch f {
	case FeatureCopy:
		_, ok := b.(Copier)
		return ok
	case FeatureDeleteBatch:
		_, ok := b.(BatchDeleter)
		return ok
	}
	return false
}

// ReadAll reads a whole object.
func ReadAll(ctx context.Context, b Bucket, key string) ([]byte, ObjectInfo, error) {
	r, info, err := b.Get(ctx, key)
	if err != nil {
		return nil, ObjectInfo{}, err
	}
	defer func() { _ = r.Close() }()
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, ObjectInfo{}, fmt.Errorf("reading %s: %w", key, err)
	}
	return data, info, nil
}

// PutBytes writes data as an object.
func PutBytes(ctx context.Context, b Bucket, key string, data []byte, opts ...PutOption) (ObjectInfo, error) {
	return b.Put(ctx, key, bytes.NewReader(data), int64(len(data)), opts...)
}

// Copy copies src to dst within b. It uses server-side copy if b supports
// it, and otherwise reads src and writes it to dst, applying opts to the
// write. The fallback returns ErrConflict if src changes while it reads it.
func Copy(ctx context.Context, b Bucket, dst, src string, opts ...CopyOption) (ObjectInfo, error) {
	if c, ok := b.(Copier); ok {
		return c.Copy(ctx, dst, src, opts...)
	}
	// Get doesn't report metadata, so Head src first, and check Get read
	// the same version.
	head, err := b.Head(ctx, src)
	if err != nil {
		return ObjectInfo{}, err
	}
	r, info, err := b.Get(ctx, src)
	if err != nil {
		return ObjectInfo{}, err
	}
	defer func() { _ = r.Close() }()
	if info.Version != head.Version {
		return ObjectInfo{}, fmt.Errorf("copy %s to %s: source changed while copying: %w", src, dst, ErrConflict)
	}
	put := []PutOption{ContentType(info.ContentType), Metadata(head.Metadata)}
	o := NewCopyOptions(opts...)
	if o.IfMatch != "" {
		put = append(put, IfMatch(o.IfMatch))
	}
	if o.IfNotExist {
		put = append(put, IfNotExist())
	}
	return b.Put(ctx, dst, r, info.Size, put...)
}

// DeleteBatch deletes keys from b. It uses batch deletes if b supports them,
// and otherwise deletes keys one at a time. It returns a *BatchDeleteError
// if it couldn't delete some of them.
func DeleteBatch(ctx context.Context, b Bucket, keys []string) error {
	if d, ok := b.(BatchDeleter); ok {
		return d.DeleteBatch(ctx, keys)
	}
	errs := make(map[string]error)
	for _, key := range keys {
		if err := b.Delete(ctx, key); err != nil {
			errs[key] = err
		}
	}
	if len(errs) > 0 {
		return &BatchDeleteError{Errs: errs}
	}
	return nil
}

// Objects iterates over every object whose key starts with prefix, fetching
// pages as it goes. It skips the prefixes a Delimiter groups. If a page
// fails, it yields the error and stops.
func Objects(ctx context.Context, b Bucket, prefix string, opts ...ListOption) iter.Seq2[ObjectInfo, error] {
	return func(yield func(ObjectInfo, error) bool) {
		opts := slices.Clip(opts)
		token := NewListOptions(opts...).PageToken
		for {
			page, err := b.List(ctx, prefix, append(opts, PageToken(token))...)
			if err != nil {
				yield(ObjectInfo{}, err)
				return
			}
			for _, obj := range page.Objects {
				if !yield(obj, nil) {
					return
				}
			}
			if page.NextPageToken == "" {
				return
			}
			token = page.NextPageToken
		}
	}
}
