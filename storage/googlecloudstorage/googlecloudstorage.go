// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package googlecloudstorage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strconv"
	"strings"

	gcs "cloud.google.com/go/storage"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/iterator"

	"github.com/podplane/adapters/storage"
)

const (
	// defaultLimit is how many results List returns without a Limit,
	// matching S3.
	defaultLimit = 1000
	// maxSingleRequestSize is the largest object Put sends in one request.
	// Larger objects, and those of unknown size, take a resumable upload in
	// chunks of the library's default size, which is the same.
	maxSingleRequestSize = 16 << 20
)

// Config configures a Bucket. Credentials come from Application Default
// Credentials, such as GOOGLE_APPLICATION_CREDENTIALS or the metadata
// server, and are never read from configuration files.
type Config struct {
	// Bucket is the bucket's name.
	Bucket string `json:"bucket"`
	// StorageClass is the storage class of every object written, such as
	// NEARLINE. Empty uses the bucket's default, usually STANDARD.
	StorageClass string `json:"storage_class"`
	// KMSKeyName is the Cloud KMS key that encrypts every object written,
	// such as projects/p/locations/l/keyRings/r/cryptoKeys/k. Empty uses the
	// bucket's default encryption.
	KMSKeyName string `json:"kms_key_name"`
}

// Bucket is a storage.Bucket backed by a Google Cloud Storage bucket.
type Bucket struct {
	client *gcs.Client
	bucket *gcs.BucketHandle
	// class and kmsKeyName apply to every write.
	class, kmsKeyName string
	// owned means Close closes client, which New created.
	owned bool
}

var (
	_ storage.Bucket = (*Bucket)(nil)
	_ storage.Copier = (*Bucket)(nil)
)

// New returns a Bucket for cfg, with a new client. Close it when done.
func New(ctx context.Context, cfg Config) (*Bucket, error) {
	if cfg.Bucket == "" {
		return nil, errors.New("googlecloudstorage: bucket is required")
	}
	client, err := gcs.NewClient(ctx)
	if err != nil {
		return nil, fmt.Errorf("googlecloudstorage: creating client: %w", err)
	}
	b := NewFromClient(client, cfg)
	b.owned = true
	return b, nil
}

// NewFromClient returns a Bucket for cfg that uses client. Closing the
// Bucket doesn't close client.
func NewFromClient(client *gcs.Client, cfg Config) *Bucket {
	return &Bucket{client: client, bucket: client.Bucket(cfg.Bucket), class: cfg.StorageClass, kmsKeyName: cfg.KMSKeyName}
}

// Close closes the client if New created it.
func (b *Bucket) Close() error {
	if !b.owned {
		return nil
	}
	return b.client.Close()
}

// Get opens an object for reading.
func (b *Bucket) Get(ctx context.Context, key string, options ...storage.GetOption) (io.ReadCloser, storage.ObjectInfo, error) {
	opts := storage.NewGetOptions(options...)
	if opts.Offset < 0 || opts.Length < 0 {
		return nil, storage.ObjectInfo{}, fmt.Errorf("get %s: negative offset or length: %w", key, storage.ErrInvalidRange)
	}
	length := int64(-1)
	if opts.Length > 0 {
		length = opts.Length
	}
	// Read objects as stored, so a gzip-encoded object isn't decompressed
	// and its size matches Head's.
	obj := b.bucket.Object(key)
	r, err := obj.ReadCompressed(true).NewRangeReader(ctx, opts.Offset, length)
	if isAcceptEncodingRejected(err) {
		// A client using JSON reads can't read as stored, but reads other
		// objects the same either way.
		r, err = obj.NewRangeReader(ctx, opts.Offset, length)
	}
	if err != nil {
		return nil, storage.ObjectInfo{}, fmt.Errorf("get %s: %w", key, mapError(err))
	}
	if r.Attrs.Decompressed {
		// GCS decompresses some objects even when asked not to, such as
		// gzip-encoded ones whose content type is itself gzip. Their size
		// wouldn't match Head's, and GCS ignores the range.
		_ = r.Close()
		return nil, storage.ObjectInfo{}, fmt.Errorf("get %s: object is gzip-encoded and Cloud Storage would only serve it decompressed", key)
	}
	return r, storage.ObjectInfo{
		Key:          key,
		Size:         r.Attrs.Size,
		Version:      version(r.Attrs.Generation),
		LastModified: r.Attrs.LastModified,
		ContentType:  r.Attrs.ContentType,
	}, nil
}

// Head describes an object.
func (b *Bucket) Head(ctx context.Context, key string) (storage.ObjectInfo, error) {
	attrs, err := b.bucket.Object(key).Attrs(ctx)
	if err != nil {
		return storage.ObjectInfo{}, fmt.Errorf("head %s: %w", key, mapError(err))
	}
	return info(attrs), nil
}

// Put writes an object. Objects of known size up to 16 MiB take one
// request; others take a resumable upload. Either way, its conditions apply
// to the whole write.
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
	obj, err := b.conditional(key, opts.IfMatch, opts.IfNotExist)
	if err != nil {
		return storage.ObjectInfo{}, fmt.Errorf("put %s: %w", key, err)
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel() // Abandons the upload if it fails part way.
	w := obj.NewWriter(ctx)
	w.ContentType = opts.ContentType
	w.Metadata = maps.Clone(opts.Metadata)
	w.StorageClass = b.class
	w.KMSKeyName = b.kmsKeyName
	if size >= 0 && size <= maxSingleRequestSize {
		w.ChunkSize = 0
	}
	var n int64
	if size < 0 {
		n, err = io.Copy(w, body)
	} else {
		n, err = io.CopyN(w, body, size)
	}
	if err != nil {
		cancel()
		_ = w.Close()
		if errors.Is(err, io.EOF) {
			return storage.ObjectInfo{}, fmt.Errorf("put %s: body has %d bytes, expected %d", key, n, size)
		}
		return storage.ObjectInfo{}, fmt.Errorf("put %s: %w", key, mapError(err))
	}
	if err := w.Close(); err != nil {
		return storage.ObjectInfo{}, fmt.Errorf("put %s: %w", key, mapError(err))
	}
	return info(w.Attrs()), nil
}

// Delete deletes an object.
func (b *Bucket) Delete(ctx context.Context, key string, options ...storage.DeleteOption) error {
	opts := storage.NewDeleteOptions(options...)
	obj, err := b.conditional(key, opts.IfMatch, false)
	if err != nil {
		return fmt.Errorf("delete %s: %w", key, err)
	}
	err = mapError(obj.Delete(ctx))
	switch {
	case err == nil:
		return nil
	case errors.Is(err, storage.ErrNotFound) && opts.IfMatch == "":
		return nil
	case errors.Is(err, storage.ErrNotFound):
		return fmt.Errorf("delete %s: object doesn't exist: %w", key, storage.ErrPreconditionFailed)
	}
	return fmt.Errorf("delete %s: %w", key, err)
}

// List returns one page of objects.
func (b *Bucket) List(ctx context.Context, prefix string, options ...storage.ListOption) (storage.ListPage, error) {
	opts := storage.NewListOptions(options...)
	query := &gcs.Query{Prefix: prefix, Delimiter: opts.Delimiter}
	// Prefixes come back whatever the selection.
	if err := query.SetAttrSelection([]string{"Name", "Size", "Generation", "Updated"}); err != nil {
		return storage.ListPage{}, err
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = defaultLimit
	}
	var attrs []*gcs.ObjectAttrs
	next, err := iterator.NewPager(b.bucket.Objects(ctx, query), limit, opts.PageToken).NextPage(&attrs)
	if err != nil {
		return storage.ListPage{}, fmt.Errorf("list %s: %w", prefix, mapError(err))
	}
	page := storage.ListPage{NextPageToken: next}
	for _, a := range attrs {
		if a.Prefix != "" {
			page.Prefixes = append(page.Prefixes, a.Prefix)
			continue
		}
		page.Objects = append(page.Objects, storage.ObjectInfo{
			Key:          a.Name,
			Size:         a.Size,
			Version:      version(a.Generation),
			LastModified: a.Updated,
		})
	}
	return page, nil
}

// Copy copies src to dst within the bucket. Google Cloud Storage may copy
// a large object in several requests, but applies the conditions once.
// With a storage class configured, it reads src's attributes first, to
// copy them along with the new class.
func (b *Bucket) Copy(ctx context.Context, dst, src string, options ...storage.CopyOption) (storage.ObjectInfo, error) {
	opts := storage.NewCopyOptions(options...)
	if opts.IfMatch != "" && opts.IfNotExist {
		return storage.ObjectInfo{}, fmt.Errorf("copy %s to %s: IfMatch and IfNotExist can't both be set", src, dst)
	}
	obj, err := b.conditional(dst, opts.IfMatch, opts.IfNotExist)
	if err != nil {
		return storage.ObjectInfo{}, fmt.Errorf("copy %s to %s: %w", src, dst, err)
	}
	source := b.bucket.Object(src)
	var srcAttrs *gcs.ObjectAttrs
	if b.class != "" {
		// Setting any attribute replaces all of src's, so set them all,
		// from the version this copies.
		if srcAttrs, err = source.Attrs(ctx); err != nil {
			return storage.ObjectInfo{}, fmt.Errorf("copy %s to %s: %w", src, dst, mapError(err))
		}
		source = source.Generation(srcAttrs.Generation)
	}
	copier := obj.CopierFrom(source)
	copier.DestinationKMSKeyName = b.kmsKeyName
	if srcAttrs != nil {
		copier.ContentType = srcAttrs.ContentType
		copier.ContentEncoding = srcAttrs.ContentEncoding
		copier.ContentLanguage = srcAttrs.ContentLanguage
		copier.ContentDisposition = srcAttrs.ContentDisposition
		copier.CacheControl = srcAttrs.CacheControl
		copier.Metadata = srcAttrs.Metadata
		copier.StorageClass = b.class
	}
	attrs, err := copier.Run(ctx)
	if err != nil {
		return storage.ObjectInfo{}, fmt.Errorf("copy %s to %s: %w", src, dst, mapError(err))
	}
	return info(attrs), nil
}

// conditional returns the handle for key with a write's conditions, and
// with retries off if it has any.
func (b *Bucket) conditional(key string, ifMatch storage.Version, ifNotExist bool) (*gcs.ObjectHandle, error) {
	obj := b.bucket.Object(key)
	var cond gcs.Conditions
	switch {
	case ifNotExist:
		cond.DoesNotExist = true
	case ifMatch != "":
		// Accept the quoted form storage.ETag returns too.
		gen, err := strconv.ParseInt(strings.Trim(string(ifMatch), `"`), 10, 64)
		if err != nil || gen <= 0 {
			// No object has a version that isn't a generation.
			return nil, fmt.Errorf("version %q isn't a generation: %w", ifMatch, storage.ErrPreconditionFailed)
		}
		cond.GenerationMatch = gen
	default:
		return obj, nil
	}
	return obj.If(cond).Retryer(gcs.WithPolicy(gcs.RetryNever)), nil
}

// isAcceptEncodingRejected reports whether err is the error that
// google.golang.org/api's internal/gensupport returns for a request with an
// Accept-Encoding header, which ReadCompressed sets. The client library
// sends reads through it when built with gcs.WithJSONReads. The error isn't
// exported, so this matches its message.
func isAcceptEncodingRejected(err error) bool {
	return err != nil && strings.Contains(err.Error(), "custom Accept-Encoding headers not allowed")
}

// mapError wraps err with the storage error it means, if any.
func mapError(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, gcs.ErrObjectNotExist):
		return fmt.Errorf("%w: %w", storage.ErrNotFound, err)
	case errors.Is(err, gcs.ErrBucketNotExist):
		return fmt.Errorf("%w: %w", storage.ErrBucketNotFound, err)
	}
	var apiErr *googleapi.Error
	if !errors.As(err, &apiErr) {
		return err
	}
	switch apiErr.Code {
	case http.StatusNotFound:
		// The library reports a missing object as ErrObjectNotExist, so
		// another 404, such as from an upload, means the bucket is missing.
		return fmt.Errorf("%w: %w", storage.ErrBucketNotFound, err)
	case http.StatusPreconditionFailed:
		return fmt.Errorf("%w: %w", storage.ErrPreconditionFailed, err)
	case http.StatusRequestedRangeNotSatisfiable:
		return fmt.Errorf("%w: %w", storage.ErrInvalidRange, err)
	}
	return err
}

// info converts an object's attributes.
func info(a *gcs.ObjectAttrs) storage.ObjectInfo {
	return storage.ObjectInfo{
		Key:          a.Name,
		Size:         a.Size,
		Version:      version(a.Generation),
		LastModified: a.Updated,
		ContentType:  a.ContentType,
		Metadata:     a.Metadata,
	}
}

// version returns the Version for an object generation.
func version(generation int64) storage.Version {
	return storage.Version(strconv.FormatInt(generation, 10))
}
