// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package storage

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

var (
	// ErrNotFound means the object doesn't exist. It also matches
	// fs.ErrNotExist.
	ErrNotFound error = notExistError("object not found")

	// ErrBucketNotFound means the bucket doesn't exist. It also matches
	// fs.ErrNotExist, but not ErrNotFound. List always reports a missing
	// bucket this way, but Head can't tell one from a missing object on any
	// provider, and Google Cloud Storage can't on Get or Delete either. A
	// program that only reads should List with a Limit of 1 at startup, so a
	// misconfigured bucket fails then rather than looking empty.
	ErrBucketNotFound error = notExistError("bucket not found")

	// ErrPreconditionFailed means a write's IfMatch or IfNotExist condition
	// didn't hold, so nothing was written.
	ErrPreconditionFailed = errors.New("precondition failed")

	// ErrConflict means a conditional write raced another request for the
	// same object, and the provider couldn't tell whether the condition
	// held. Nothing was written, and it's safe to retry. S3 reports it as
	// 409 ConditionalRequestConflict.
	ErrConflict = errors.New("conflicting concurrent request")

	// ErrInvalidRange means a ranged read started past the object's end.
	ErrInvalidRange = errors.New("invalid range")

	// ErrInvalidMetadata means a write's metadata breaks ValidateMetadata's
	// rules, so nothing was written.
	ErrInvalidMetadata = errors.New("invalid metadata")
)

// notExistError is a sentinel error that also matches fs.ErrNotExist, so
// code written for file systems recognises missing objects.
type notExistError string

// Error returns the message.
func (e notExistError) Error() string { return string(e) }

// Is reports whether target is fs.ErrNotExist.
func (e notExistError) Is(target error) bool { return target == fs.ErrNotExist }

// Version identifies one version of an object, such as an S3 ETag or a
// Google Cloud Storage generation. It's opaque: compare it only with other
// versions from the same bucket, and pass it back unchanged or in the
// quoted form ETag returns, which every adapter accepts.
//
// A write with different content always makes a new version, but on S3,
// whose ETags hash an object's content, rewriting the same content can keep
// the same version. Code that needs every write to change the version, such
// as a lease renewal, should change the content each time.
type Version string

// ETag returns v as an HTTP entity tag, quoting it if it isn't already, for
// callers that hand versions to HTTP clients. Every adapter accepts the
// result back as a Version.
func ETag(v Version) string {
	s := string(v)
	if s == "" || strings.HasPrefix(s, `"`) || strings.HasPrefix(s, `W/"`) {
		return s
	}
	return `"` + s + `"`
}

// ObjectInfo describes an object.
type ObjectInfo struct {
	Key     string
	Size    int64
	Version Version
	// LastModified is zero after a Put on providers that don't report it,
	// such as S3.
	LastModified time.Time
	// ContentType is empty in List results, which don't include it.
	ContentType string
	// Metadata is the object's custom metadata. Only Head, Put and Copy
	// report it; Get and List leave it nil.
	Metadata map[string]string
}

// GetOptions controls a read.
type GetOptions struct {
	// Offset is where to start reading.
	Offset int64
	// Length is how many bytes to read. Zero reads to the end.
	Length int64
}

// PutOptions controls a write.
type PutOptions struct {
	ContentType string
	// Metadata is custom metadata to store with the object, following
	// ValidateMetadata's rules.
	Metadata map[string]string
	// IfMatch writes only if the object's current version is IfMatch.
	IfMatch Version
	// IfNotExist writes only if no object exists at the key.
	IfNotExist bool
}

// CopyOptions controls a copy. Its conditions apply to the destination,
// which gets the source's content type and metadata.
type CopyOptions struct {
	// IfMatch copies only if the destination's current version is IfMatch.
	IfMatch Version
	// IfNotExist copies only if no object exists at the destination.
	IfNotExist bool
}

// DeleteOptions controls a delete.
type DeleteOptions struct {
	// IfMatch deletes only if the object's current version is IfMatch.
	IfMatch Version
}

// ListOptions controls one List call.
type ListOptions struct {
	// Prefix limits results to keys that start with it.
	Prefix string
	// Delimiter, usually "/", groups keys that contain it after Prefix into
	// ListPage.Prefixes instead of listing them.
	Delimiter string
	// PageToken continues from a previous page's NextPageToken.
	PageToken string
	// Limit is the most results to return. Zero lets the provider choose,
	// usually 1000.
	Limit int
}

// ListPage is one page of List results.
type ListPage struct {
	// Objects are in lexical key order.
	Objects []ObjectInfo
	// Prefixes are the key prefixes, ending in the delimiter, that group
	// keys when ListOptions.Delimiter is set.
	Prefixes []string
	// NextPageToken continues the listing. It's empty on the last page.
	NextPageToken string
}

// Bucket is an object storage bucket.
//
// Methods return errors matching ErrNotFound, ErrBucketNotFound,
// ErrPreconditionFailed and ErrConflict where their documentation says so. Other errors wrap the
// provider's own, so errors.As can still inspect them.
type Bucket interface {
	// Get opens an object for reading. ObjectInfo describes the version the
	// reader returns, and its Size is the whole object's, even for a ranged
	// read. It returns ErrNotFound if the object doesn't exist, and
	// ErrInvalidRange if opts.Offset is past its end.
	Get(ctx context.Context, key string, opts GetOptions) (io.ReadCloser, ObjectInfo, error)

	// Head describes an object without reading it. It returns ErrNotFound if
	// the object doesn't exist.
	Head(ctx context.Context, key string) (ObjectInfo, error)

	// Put writes body as the object at key, and returns the new object's
	// info, including its new version. size is body's length, or -1 if it's
	// unknown, which some providers handle less efficiently. The object
	// appears whole or not at all, however many requests the write takes.
	//
	// It returns ErrPreconditionFailed if opts.IfMatch doesn't match the
	// current version or the object doesn't exist, or if opts.IfNotExist is
	// set and the object exists. It may return ErrConflict instead when a
	// conditional write races another. It returns ErrInvalidMetadata if
	// opts.Metadata breaks ValidateMetadata's rules.
	Put(ctx context.Context, key string, body io.Reader, size int64, opts PutOptions) (ObjectInfo, error)

	// Delete deletes an object. Deleting an object that doesn't exist
	// succeeds, unless opts.IfMatch is set, when it returns
	// ErrPreconditionFailed, as it does if IfMatch doesn't match.
	Delete(ctx context.Context, key string, opts DeleteOptions) error

	// List returns one page of the objects whose keys start with
	// opts.Prefix. It returns ErrBucketNotFound if the bucket doesn't exist.
	List(ctx context.Context, opts ListOptions) (ListPage, error)
}

// Copier is a Bucket that can copy objects without reading them. Use Copy,
// which falls back to reading and writing them.
type Copier interface {
	// Copy copies src to dst and returns dst's info. It returns ErrNotFound
	// if src doesn't exist, and ErrPreconditionFailed if opts' conditions
	// don't hold for dst.
	Copy(ctx context.Context, dst, src string, opts CopyOptions) (ObjectInfo, error)
}

// BatchDeleter is a Bucket that can delete many objects per request. Use
// DeleteBatch, which falls back to deleting them one at a time.
type BatchDeleter interface {
	// DeleteBatch deletes keys, however many requests that takes. It
	// returns a *BatchDeleteError if it couldn't delete some of them.
	// Deleting a key that doesn't exist succeeds.
	DeleteBatch(ctx context.Context, keys []string) error
}

// BatchDeleteError reports the keys DeleteBatch couldn't delete.
type BatchDeleteError struct {
	// Errs holds why each key wasn't deleted.
	Errs map[string]error
}

// Error summarises the failures, naming the first key in lexical order.
func (e *BatchDeleteError) Error() string {
	keys := slices.Sorted(maps.Keys(e.Errs))
	if len(keys) == 0 {
		return "deleting objects"
	}
	msg := "deleting " + keys[0]
	if len(keys) > 1 {
		msg += " and " + strconv.Itoa(len(keys)-1) + " other objects"
	}
	return msg + ": " + e.Errs[keys[0]].Error()
}

// Unwrap returns every key's error, so errors.Is can check for causes such
// as context.Canceled.
func (e *BatchDeleteError) Unwrap() []error {
	errs := make([]error, 0, len(e.Errs))
	for _, err := range e.Errs {
		errs = append(errs, err)
	}
	return errs
}
