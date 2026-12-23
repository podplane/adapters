// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package storage

import (
	"context"
	"io"
	"strings"
)

// WithPrefix returns a Bucket that keeps its objects under prefix in b,
// usually a path ending in "/". Its callers use keys without the prefix,
// and see them that way in results. It keeps b's Copier and BatchDeleter,
// so Supports reports the same features for both.
//
// Close b itself when done: the returned Bucket has no Close.
func WithPrefix(b Bucket, prefix string) Bucket {
	if prefix == "" {
		return b
	}
	p := &prefixed{b: b, prefix: prefix}
	_, copies := b.(Copier)
	_, batches := b.(BatchDeleter)
	switch {
	case copies && batches:
		return prefixedCopierBatchDeleter{p}
	case copies:
		return prefixedCopier{p}
	case batches:
		return prefixedBatchDeleter{p}
	}
	return p
}

// prefixed is a Bucket whose keys live under a prefix in another bucket.
type prefixed struct {
	b      Bucket
	prefix string
}

// prefixedCopier is a prefixed bucket over a Copier.
type prefixedCopier struct{ *prefixed }

// prefixedBatchDeleter is a prefixed bucket over a BatchDeleter.
type prefixedBatchDeleter struct{ *prefixed }

// prefixedCopierBatchDeleter is a prefixed bucket over a Copier and
// BatchDeleter.
type prefixedCopierBatchDeleter struct{ *prefixed }

// Get opens the object at the prefixed key.
func (p *prefixed) Get(ctx context.Context, key string, opts ...GetOption) (io.ReadCloser, ObjectInfo, error) {
	r, info, err := p.b.Get(ctx, p.prefix+key, opts...)
	return r, p.strip(info), err
}

// Head describes the object at the prefixed key.
func (p *prefixed) Head(ctx context.Context, key string) (ObjectInfo, error) {
	info, err := p.b.Head(ctx, p.prefix+key)
	return p.strip(info), err
}

// Put writes the object at the prefixed key.
func (p *prefixed) Put(ctx context.Context, key string, body io.Reader, size int64, opts ...PutOption) (ObjectInfo, error) {
	info, err := p.b.Put(ctx, p.prefix+key, body, size, opts...)
	return p.strip(info), err
}

// Delete deletes the object at the prefixed key.
func (p *prefixed) Delete(ctx context.Context, key string, opts ...DeleteOption) error {
	return p.b.Delete(ctx, p.prefix+key, opts...)
}

// List lists objects under the prefix, without it in their keys.
func (p *prefixed) List(ctx context.Context, prefix string, opts ...ListOption) (ListPage, error) {
	page, err := p.b.List(ctx, p.prefix+prefix, opts...)
	for i := range page.Objects {
		page.Objects[i] = p.strip(page.Objects[i])
	}
	for i, prefix := range page.Prefixes {
		page.Prefixes[i] = strings.TrimPrefix(prefix, p.prefix)
	}
	return page, err
}

// strip removes the prefix from info's key.
func (p *prefixed) strip(info ObjectInfo) ObjectInfo {
	info.Key = strings.TrimPrefix(info.Key, p.prefix)
	return info
}

// copy copies between prefixed keys. b must be a Copier.
func (p *prefixed) copy(ctx context.Context, dst, src string, opts ...CopyOption) (ObjectInfo, error) {
	info, err := p.b.(Copier).Copy(ctx, p.prefix+dst, p.prefix+src, opts...)
	return p.strip(info), err
}

// deleteBatch deletes prefixed keys, reporting failures without the
// prefix. b must be a BatchDeleter.
func (p *prefixed) deleteBatch(ctx context.Context, keys []string) error {
	full := make([]string, len(keys))
	for i, key := range keys {
		full[i] = p.prefix + key
	}
	err := p.b.(BatchDeleter).DeleteBatch(ctx, full)
	batchErr, ok := err.(*BatchDeleteError)
	if !ok {
		return err
	}
	errs := make(map[string]error, len(batchErr.Errs))
	for key, keyErr := range batchErr.Errs {
		errs[strings.TrimPrefix(key, p.prefix)] = keyErr
	}
	return &BatchDeleteError{Errs: errs}
}

// Copy copies between prefixed keys natively.
func (p prefixedCopier) Copy(ctx context.Context, dst, src string, opts ...CopyOption) (ObjectInfo, error) {
	return p.copy(ctx, dst, src, opts...)
}

// DeleteBatch deletes prefixed keys natively.
func (p prefixedBatchDeleter) DeleteBatch(ctx context.Context, keys []string) error {
	return p.deleteBatch(ctx, keys)
}

// Copy copies between prefixed keys natively.
func (p prefixedCopierBatchDeleter) Copy(ctx context.Context, dst, src string, opts ...CopyOption) (ObjectInfo, error) {
	return p.copy(ctx, dst, src, opts...)
}

// DeleteBatch deletes prefixed keys natively.
func (p prefixedCopierBatchDeleter) DeleteBatch(ctx context.Context, keys []string) error {
	return p.deleteBatch(ctx, keys)
}
