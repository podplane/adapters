// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package memory

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/podplane/adapters/internal/storage/listpage"
	"github.com/podplane/adapters/storage"
)

// Bucket is an in-memory storage.Bucket. The zero value is an empty bucket
// ready to use, and it's safe for concurrent use.
type Bucket struct {
	mu      sync.Mutex
	objects map[string]object
	// versions counts writes, so every write gets a new version.
	versions int64
}

// object is one stored object. Its data is never changed in place.
type object struct {
	data        []byte
	version     storage.Version
	modified    time.Time
	contentType string
	metadata    map[string]string
}

var (
	_ storage.Bucket       = (*Bucket)(nil)
	_ storage.Copier       = (*Bucket)(nil)
	_ storage.BatchDeleter = (*Bucket)(nil)
)

// Get opens an object for reading.
func (b *Bucket) Get(ctx context.Context, key string, options ...storage.GetOption) (io.ReadCloser, storage.ObjectInfo, error) {
	opts := storage.NewGetOptions(options...)
	if err := ctx.Err(); err != nil {
		return nil, storage.ObjectInfo{}, err
	}
	b.mu.Lock()
	obj, ok := b.objects[key]
	b.mu.Unlock()
	if !ok {
		return nil, storage.ObjectInfo{}, fmt.Errorf("get %s: %w", key, storage.ErrNotFound)
	}
	size := int64(len(obj.data))
	if opts.Offset < 0 || opts.Length < 0 || (opts.Offset > 0 && opts.Offset >= size) {
		return nil, storage.ObjectInfo{}, fmt.Errorf("get %s at offset %d: %w", key, opts.Offset, storage.ErrInvalidRange)
	}
	end := size
	if opts.Length > 0 {
		end = min(size, opts.Offset+opts.Length)
	}
	// Objects are never modified in place, so the reader can share data.
	return io.NopCloser(bytes.NewReader(obj.data[opts.Offset:end])), obj.info(key), nil
}

// Head describes an object.
func (b *Bucket) Head(ctx context.Context, key string) (storage.ObjectInfo, error) {
	if err := ctx.Err(); err != nil {
		return storage.ObjectInfo{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	obj, ok := b.objects[key]
	if !ok {
		return storage.ObjectInfo{}, fmt.Errorf("head %s: %w", key, storage.ErrNotFound)
	}
	return obj.full(key), nil
}

// Put writes an object.
func (b *Bucket) Put(ctx context.Context, key string, body io.Reader, size int64, options ...storage.PutOption) (storage.ObjectInfo, error) {
	opts := storage.NewPutOptions(options...)
	if opts.IfMatch != "" && opts.IfNotExist {
		return storage.ObjectInfo{}, fmt.Errorf("put %s: IfMatch and IfNotExist can't both be set", key)
	}
	if size < -1 {
		return storage.ObjectInfo{}, fmt.Errorf("put %s: invalid size %d", key, size)
	}
	if err := storage.ValidateMetadata(opts.Metadata); err != nil {
		return storage.ObjectInfo{}, fmt.Errorf("put %s: %w", key, err)
	}
	if size >= 0 {
		body = io.LimitReader(body, size)
	}
	data, err := io.ReadAll(body)
	if err != nil {
		return storage.ObjectInfo{}, fmt.Errorf("put %s: reading body: %w", key, err)
	}
	if size >= 0 && int64(len(data)) != size {
		return storage.ObjectInfo{}, fmt.Errorf("put %s: body has %d bytes, expected %d", key, len(data), size)
	}
	if err := ctx.Err(); err != nil {
		return storage.ObjectInfo{}, err
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.check(key, opts.IfMatch, opts.IfNotExist); err != nil {
		return storage.ObjectInfo{}, fmt.Errorf("put %s: %w", key, err)
	}
	return b.store(key, data, opts.ContentType, maps.Clone(opts.Metadata)).full(key), nil
}

// Delete deletes an object.
func (b *Bucket) Delete(ctx context.Context, key string, options ...storage.DeleteOption) error {
	opts := storage.NewDeleteOptions(options...)
	if err := ctx.Err(); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if opts.IfMatch != "" {
		if err := b.check(key, opts.IfMatch, false); err != nil {
			return fmt.Errorf("delete %s: %w", key, err)
		}
	}
	delete(b.objects, key)
	return nil
}

// List returns one page of objects.
func (b *Bucket) List(ctx context.Context, prefix string, options ...storage.ListOption) (storage.ListPage, error) {
	opts := storage.NewListOptions(options...)
	if err := ctx.Err(); err != nil {
		return storage.ListPage{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	keys := make([]string, 0, len(b.objects))
	for key := range b.objects {
		keys = append(keys, key)
	}
	return listpage.FromKeys(keys, prefix, opts, func(key string) storage.ObjectInfo { return b.objects[key].info(key) }), nil
}

// Copy copies src to dst.
func (b *Bucket) Copy(ctx context.Context, dst, src string, options ...storage.CopyOption) (storage.ObjectInfo, error) {
	opts := storage.NewCopyOptions(options...)
	if opts.IfMatch != "" && opts.IfNotExist {
		return storage.ObjectInfo{}, fmt.Errorf("copy %s to %s: IfMatch and IfNotExist can't both be set", src, dst)
	}
	if err := ctx.Err(); err != nil {
		return storage.ObjectInfo{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	obj, ok := b.objects[src]
	if !ok {
		return storage.ObjectInfo{}, fmt.Errorf("copy %s to %s: %w", src, dst, storage.ErrNotFound)
	}
	if err := b.check(dst, opts.IfMatch, opts.IfNotExist); err != nil {
		return storage.ObjectInfo{}, fmt.Errorf("copy %s to %s: %w", src, dst, err)
	}
	return b.store(dst, obj.data, obj.contentType, obj.metadata).full(dst), nil
}

// DeleteBatch deletes keys.
func (b *Bucket) DeleteBatch(ctx context.Context, keys []string) error {
	if err := ctx.Err(); err != nil {
		errs := make(map[string]error, len(keys))
		for _, key := range keys {
			errs[key] = err
		}
		return &storage.BatchDeleteError{Errs: errs}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, key := range keys {
		delete(b.objects, key)
	}
	return nil
}

// check returns why a write to key with these conditions mustn't happen, if
// it mustn't. b.mu must be held.
func (b *Bucket) check(key string, ifMatch storage.Version, ifNotExist bool) error {
	obj, exists := b.objects[key]
	switch {
	case ifNotExist && exists:
		return fmt.Errorf("object exists: %w", storage.ErrPreconditionFailed)
	case ifMatch != "" && !exists:
		return fmt.Errorf("object doesn't exist: %w", storage.ErrPreconditionFailed)
	case ifMatch != "" && obj.version != unquote(ifMatch):
		return fmt.Errorf("version is %s, not %s: %w", obj.version, ifMatch, storage.ErrPreconditionFailed)
	}
	return nil
}

// store writes an object with a new version, and describes it. b.mu must
// be held, and nothing may change metadata afterwards.
func (b *Bucket) store(key string, data []byte, contentType string, metadata map[string]string) object {
	if b.objects == nil {
		b.objects = make(map[string]object)
	}
	b.versions++
	obj := object{
		data:        data,
		version:     storage.Version(strconv.FormatInt(b.versions, 10)),
		modified:    time.Now(),
		contentType: contentType,
		metadata:    metadata,
	}
	b.objects[key] = obj
	return obj
}

// info describes the object stored at key, without its metadata, as Get
// and List do.
func (o object) info(key string) storage.ObjectInfo {
	return storage.ObjectInfo{
		Key:          key,
		Size:         int64(len(o.data)),
		Version:      o.version,
		LastModified: o.modified,
		ContentType:  o.contentType,
	}
}

// full describes the object stored at key, with a copy of its metadata, as
// Head, Put and Copy do.
func (o object) full(key string) storage.ObjectInfo {
	info := o.info(key)
	info.Metadata = maps.Clone(o.metadata)
	return info
}

// unquote returns v without the quotes storage.ETag adds.
func unquote(v storage.Version) storage.Version {
	return storage.Version(strings.TrimSuffix(strings.TrimPrefix(string(v), `"`), `"`))
}
