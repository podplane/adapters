// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package filesystem

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"

	"github.com/podplane/adapters/internal/storage/listpage"
	"github.com/podplane/adapters/storage"
)

// maxHeaderSize bounds an object's header line, which holds at most
// storage.MaxMetadataSize bytes of metadata, a content type and a version.
const maxHeaderSize = 64 << 10

// Config configures a Bucket.
type Config struct {
	// Dir is the directory that holds the bucket. New creates it if needed.
	// Don't put anything else in it.
	Dir string `json:"dir"`
}

// Bucket is a storage.Bucket backed by a local directory. It's safe for
// concurrent use, including by other processes using the same directory.
type Bucket struct {
	// objects holds the objects, tmp their files while they're written,
	// and lockPath the lock that orders writes.
	objects, tmp, lockPath string
}

var (
	_ storage.Bucket = (*Bucket)(nil)
	_ storage.Copier = (*Bucket)(nil)
)

// header is the first line of an object's file.
type header struct {
	Version     storage.Version   `json:"version"`
	ContentType string            `json:"content_type,omitempty"`
	Metadata    map[string]string `json:"metadata,omitempty"`
}

// New returns a Bucket for cfg, creating its directory if needed.
func New(cfg Config) (*Bucket, error) {
	if cfg.Dir == "" {
		return nil, errors.New("filesystem: dir is required")
	}
	b := &Bucket{
		objects:  filepath.Join(cfg.Dir, "objects"),
		tmp:      filepath.Join(cfg.Dir, "tmp"),
		lockPath: filepath.Join(cfg.Dir, "lock"),
	}
	for _, dir := range []string{b.objects, b.tmp} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("filesystem: %w", err)
		}
	}
	// Fail now, rather than on the first write, where locks don't work.
	unlock, err := lock(b.lockPath, false)
	if err != nil {
		return nil, fmt.Errorf("filesystem: %w", err)
	}
	unlock()
	return b, nil
}

// Get opens an object for reading.
func (b *Bucket) Get(ctx context.Context, key string, options ...storage.GetOption) (io.ReadCloser, storage.ObjectInfo, error) {
	opts := storage.NewGetOptions(options...)
	if err := ctx.Err(); err != nil {
		return nil, storage.ObjectInfo{}, err
	}
	f, h, info, err := b.open(key)
	if err != nil {
		return nil, storage.ObjectInfo{}, fmt.Errorf("get %s: %w", key, err)
	}
	if opts.Offset < 0 || opts.Length < 0 || (opts.Offset > 0 && opts.Offset >= info.Size) {
		_ = f.Close()
		return nil, storage.ObjectInfo{}, fmt.Errorf("get %s at offset %d: %w", key, opts.Offset, storage.ErrInvalidRange)
	}
	length := info.Size - opts.Offset
	if opts.Length > 0 {
		length = min(length, opts.Length)
	}
	info.Metadata = nil // Get doesn't report it.
	r := io.NewSectionReader(f, h+opts.Offset, length)
	return readCloser{r, f}, info, nil
}

// Head describes an object.
func (b *Bucket) Head(ctx context.Context, key string) (storage.ObjectInfo, error) {
	if err := ctx.Err(); err != nil {
		return storage.ObjectInfo{}, err
	}
	f, _, info, err := b.open(key)
	if err != nil {
		return storage.ObjectInfo{}, fmt.Errorf("head %s: %w", key, err)
	}
	_ = f.Close()
	return info, nil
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
	h := header{ContentType: opts.ContentType, Metadata: maps.Clone(opts.Metadata)}
	info, err := b.write(ctx, key, h, func(w io.Writer) (int64, error) {
		if size < 0 {
			return io.Copy(w, body)
		}
		n, err := io.CopyN(w, body, size)
		if errors.Is(err, io.EOF) {
			return n, fmt.Errorf("body has %d bytes, expected %d", n, size)
		}
		return n, err
	}, opts.IfMatch, opts.IfNotExist)
	if err != nil {
		return storage.ObjectInfo{}, fmt.Errorf("put %s: %w", key, err)
	}
	return info, nil
}

// Delete deletes an object.
func (b *Bucket) Delete(ctx context.Context, key string, options ...storage.DeleteOption) error {
	opts := storage.NewDeleteOptions(options...)
	if err := ctx.Err(); err != nil {
		return err
	}
	rel, err := keyPath(key)
	if err != nil {
		return fmt.Errorf("delete %s: %w", key, err)
	}
	unlock, err := lock(b.lockPath, true)
	if err != nil {
		return fmt.Errorf("delete %s: %w", key, err)
	}
	defer unlock()
	path := filepath.Join(b.objects, rel)
	if opts.IfMatch != "" {
		if err := b.check(path, opts.IfMatch, false); err != nil {
			return fmt.Errorf("delete %s: %w", key, err)
		}
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("delete %s: %w", key, err)
	}
	b.removeEmptyDirs(filepath.Dir(path))
	return nil
}

// List returns one page of objects.
func (b *Bucket) List(ctx context.Context, prefix string, options ...storage.ListOption) (storage.ListPage, error) {
	opts := storage.NewListOptions(options...)
	if err := ctx.Err(); err != nil {
		return storage.ListPage{}, err
	}
	if _, err := os.Stat(b.objects); err != nil {
		return storage.ListPage{}, fmt.Errorf("list %s: %w: %w", prefix, storage.ErrBucketNotFound, err)
	}
	// A shared lock keeps listed objects from vanishing before they're
	// described.
	unlock, err := lock(b.lockPath, false)
	if err != nil {
		return storage.ListPage{}, fmt.Errorf("list %s: %w", prefix, err)
	}
	defer unlock()

	var keys []string
	start := filepath.Join(b.objects, dirPath(prefix))
	err = filepath.WalkDir(start, func(path string, d fs.DirEntry, err error) error {
		switch {
		case errors.Is(err, fs.ErrNotExist) && path == start:
			return fs.SkipAll // Nothing has the prefix.
		case err != nil:
			return err
		case d.IsDir():
			return nil
		}
		rel, err := filepath.Rel(b.objects, path)
		if err != nil {
			return err
		}
		if key, ok := pathKey(rel); ok {
			keys = append(keys, key)
		}
		return nil
	})
	if err != nil {
		return storage.ListPage{}, fmt.Errorf("list %s: %w", prefix, err)
	}

	var describeErr error
	page := listpage.FromKeys(keys, prefix, opts, func(key string) storage.ObjectInfo {
		f, _, info, err := b.open(key)
		if err != nil {
			describeErr = errors.Join(describeErr, err)
			return storage.ObjectInfo{Key: key}
		}
		_ = f.Close()
		info.ContentType, info.Metadata = "", nil // List doesn't report them.
		return info
	})
	if describeErr != nil {
		return storage.ListPage{}, fmt.Errorf("list %s: %w", prefix, describeErr)
	}
	return page, nil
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
	// The open file keeps this version even if src is replaced.
	f, h, srcInfo, err := b.open(src)
	if err != nil {
		return storage.ObjectInfo{}, fmt.Errorf("copy %s to %s: %w", src, dst, err)
	}
	defer func() { _ = f.Close() }()
	hdr := header{ContentType: srcInfo.ContentType, Metadata: srcInfo.Metadata}
	info, err := b.write(ctx, dst, hdr, func(w io.Writer) (int64, error) {
		return io.Copy(w, io.NewSectionReader(f, h, srcInfo.Size))
	}, opts.IfMatch, opts.IfNotExist)
	if err != nil {
		return storage.ObjectInfo{}, fmt.Errorf("copy %s to %s: %w", src, dst, err)
	}
	return info, nil
}

// open opens key's file and reads its header, returning the file, the
// header's length and the object's info.
func (b *Bucket) open(key string) (*os.File, int64, storage.ObjectInfo, error) {
	rel, err := keyPath(key)
	if err != nil {
		return nil, 0, storage.ObjectInfo{}, err
	}
	f, err := os.Open(filepath.Join(b.objects, rel))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0, storage.ObjectInfo{}, fmt.Errorf("%w: %w", storage.ErrNotFound, err)
	}
	if err != nil {
		return nil, 0, storage.ObjectInfo{}, err
	}
	h, n, err := readHeader(f)
	if err != nil {
		_ = f.Close()
		return nil, 0, storage.ObjectInfo{}, err
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, 0, storage.ObjectInfo{}, err
	}
	return f, n, storage.ObjectInfo{
		Key:          key,
		Size:         st.Size() - n,
		Version:      h.Version,
		LastModified: st.ModTime(),
		ContentType:  h.ContentType,
		Metadata:     h.Metadata,
	}, nil
}

// write publishes a new version of key, with h as its header and data from
// copyData, if its conditions hold.
func (b *Bucket) write(ctx context.Context, key string, h header, copyData func(io.Writer) (int64, error), ifMatch storage.Version, ifNotExist bool) (storage.ObjectInfo, error) {
	rel, err := keyPath(key)
	if err != nil {
		return storage.ObjectInfo{}, err
	}
	h.Version = storage.Version(rand.Text())
	line, err := json.Marshal(h)
	if err != nil {
		return storage.ObjectInfo{}, err
	}

	tmp, err := os.CreateTemp(b.tmp, "write-*")
	if err != nil {
		return storage.ObjectInfo{}, err
	}
	published := false
	defer func() {
		if !published {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()
	w := bufio.NewWriter(tmp)
	if _, err := w.Write(append(line, '\n')); err != nil {
		return storage.ObjectInfo{}, err
	}
	size, err := copyData(w)
	if err != nil {
		return storage.ObjectInfo{}, err
	}
	if err := w.Flush(); err != nil {
		return storage.ObjectInfo{}, err
	}
	if err := tmp.Sync(); err != nil {
		return storage.ObjectInfo{}, err
	}
	st, err := tmp.Stat()
	if err != nil {
		return storage.ObjectInfo{}, err
	}
	if err := tmp.Close(); err != nil {
		return storage.ObjectInfo{}, err
	}
	if err := ctx.Err(); err != nil {
		return storage.ObjectInfo{}, err
	}

	unlock, err := lock(b.lockPath, true)
	if err != nil {
		return storage.ObjectInfo{}, err
	}
	defer unlock()
	path := filepath.Join(b.objects, rel)
	if err := b.check(path, ifMatch, ifNotExist); err != nil {
		return storage.ObjectInfo{}, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return storage.ObjectInfo{}, err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return storage.ObjectInfo{}, err
	}
	published = true
	return storage.ObjectInfo{
		Key:          key,
		Size:         size,
		Version:      h.Version,
		LastModified: st.ModTime(),
		ContentType:  h.ContentType,
		Metadata:     maps.Clone(h.Metadata),
	}, nil
}

// check returns why a write to path with these conditions mustn't happen,
// if it mustn't. The exclusive lock must be held.
func (b *Bucket) check(path string, ifMatch storage.Version, ifNotExist bool) error {
	if ifMatch == "" && !ifNotExist {
		return nil
	}
	f, err := os.Open(path)
	exists := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	var current storage.Version
	if exists {
		h, _, err := readHeader(f)
		_ = f.Close()
		if err != nil {
			return err
		}
		current = h.Version
	}
	switch {
	case ifNotExist && exists:
		return fmt.Errorf("object exists: %w", storage.ErrPreconditionFailed)
	case ifMatch != "" && !exists:
		return fmt.Errorf("object doesn't exist: %w", storage.ErrPreconditionFailed)
	case ifMatch != "" && current != unquote(ifMatch):
		return fmt.Errorf("version is %s, not %s: %w", current, ifMatch, storage.ErrPreconditionFailed)
	}
	return nil
}

// removeEmptyDirs removes dir and its parents up to the objects directory
// while they're empty. The exclusive lock must be held, so no write is
// about to use them.
func (b *Bucket) removeEmptyDirs(dir string) {
	for dir != b.objects && strings.HasPrefix(dir, b.objects) {
		if os.Remove(dir) != nil {
			return // Not empty, or already gone.
		}
		dir = filepath.Dir(dir)
	}
}

// readHeader reads the header line at the start of f, returning it and its
// length including the newline.
func readHeader(f *os.File) (header, int64, error) {
	line, err := bufio.NewReader(io.LimitReader(f, maxHeaderSize)).ReadBytes('\n')
	if err != nil {
		return header{}, 0, fmt.Errorf("reading %s's header: %w", f.Name(), err)
	}
	var h header
	if err := json.Unmarshal(bytes.TrimSuffix(line, []byte("\n")), &h); err != nil {
		return header{}, 0, fmt.Errorf("parsing %s's header: %w", f.Name(), err)
	}
	return h, int64(len(line)), nil
}

// unquote returns v without the quotes storage.ETag adds.
func unquote(v storage.Version) storage.Version {
	return storage.Version(strings.TrimSuffix(strings.TrimPrefix(string(v), `"`), `"`))
}

// readCloser reads from one value and closes another.
type readCloser struct {
	io.Reader
	io.Closer
}
