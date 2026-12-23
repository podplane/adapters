// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package awss3

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/podplane/adapters/storage"
)

// S3 request limits.
const (
	// deleteBatchSize is the most keys one DeleteObjects request takes.
	deleteBatchSize = 1000
	// maxListKeys is the most keys one ListObjectsV2 request returns.
	maxListKeys = 1000
	// maxPutObjectSize is the largest object one PutObject request takes.
	maxPutObjectSize = 5 << 30
	// maxParts is the most parts a multipart upload takes.
	maxParts = 10000
)

// Multipart uploads.
const (
	// partSize is the size of each part of a multipart upload, unless the
	// object is too large to fit in maxParts of them.
	partSize = 16 << 20
	// abortTimeout bounds aborting a failed multipart upload.
	abortTimeout = 5 * time.Second
)

// Config configures a Bucket. Credentials come from the AWS SDK's default
// chain, such as environment variables, shared config files and instance
// roles, and are never read from configuration files.
type Config struct {
	// Bucket is the bucket's name.
	Bucket string `json:"bucket"`
	// Region is the bucket's region. It defaults to the SDK's, such as from
	// AWS_REGION, or us-east-1 for an S3-compatible endpoint.
	Region string `json:"region"`
	// Endpoint is an S3-compatible store's URL, such as
	// http://seaweedfs:8333. Leave it empty for Amazon S3.
	Endpoint string `json:"endpoint"`
	// PathStyle puts the bucket in the URL's path instead of its hostname,
	// which most S3-compatible stores need.
	PathStyle bool `json:"path_style"`
	// Profile is the shared config profile to use, if not the default.
	Profile string `json:"profile"`

	// StorageClass is the storage class of every object written, such as
	// STANDARD_IA. Empty uses the bucket's default, usually STANDARD.
	StorageClass string `json:"storage_class"`
	// ServerSideEncryption is how S3 encrypts every object written: AES256,
	// aws:kms or aws:kms:dsse. Empty uses the bucket's default encryption.
	ServerSideEncryption string `json:"server_side_encryption"`
	// KMSKeyID is the KMS key that aws:kms and aws:kms:dsse encryption use,
	// if not the account's default key for S3.
	KMSKeyID string `json:"kms_key_id"`
}

// Bucket is a storage.Bucket backed by an S3 bucket.
type Bucket struct {
	client *s3.Client
	bucket string
	// class, sse and kmsKeyID apply to every write.
	class    types.StorageClass
	sse      types.ServerSideEncryption
	kmsKeyID *string
}

var (
	_ storage.Bucket       = (*Bucket)(nil)
	_ storage.Copier       = (*Bucket)(nil)
	_ storage.BatchDeleter = (*Bucket)(nil)
)

// New returns a Bucket for cfg, with a client configured from it.
func New(ctx context.Context, cfg Config) (*Bucket, error) {
	if cfg.Bucket == "" {
		return nil, errors.New("awss3: bucket is required")
	}
	if cfg.KMSKeyID != "" && !strings.HasPrefix(cfg.ServerSideEncryption, "aws:kms") {
		return nil, errors.New("awss3: kms_key_id needs server_side_encryption aws:kms or aws:kms:dsse")
	}
	var opts []func(*config.LoadOptions) error
	if cfg.Region != "" {
		opts = append(opts, config.WithRegion(cfg.Region))
	}
	if cfg.Profile != "" {
		opts = append(opts, config.WithSharedConfigProfile(cfg.Profile))
	}
	awsCfg, err := config.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("awss3: loading AWS config: %w", err)
	}
	if awsCfg.Region == "" && cfg.Endpoint != "" {
		awsCfg.Region = "us-east-1"
	}
	client := s3.NewFromConfig(awsCfg, func(o *s3.Options) {
		if cfg.Endpoint != "" {
			o.BaseEndpoint = aws.String(cfg.Endpoint)
			// S3-compatible stores often return no response checksums,
			// which the SDK would otherwise log on every read.
			o.DisableLogOutputChecksumValidationSkipped = true
		}
		o.UsePathStyle = cfg.PathStyle
	})
	return NewFromClient(client, cfg), nil
}

// NewFromClient returns a Bucket for cfg that uses client. It uses cfg's
// Bucket and write settings, and ignores the settings for the client.
func NewFromClient(client *s3.Client, cfg Config) *Bucket {
	return &Bucket{
		client:   client,
		bucket:   cfg.Bucket,
		class:    types.StorageClass(cfg.StorageClass),
		sse:      types.ServerSideEncryption(cfg.ServerSideEncryption),
		kmsKeyID: optional(cfg.KMSKeyID),
	}
}

// Get opens an object for reading.
func (b *Bucket) Get(ctx context.Context, key string, options ...storage.GetOption) (io.ReadCloser, storage.ObjectInfo, error) {
	opts := storage.NewGetOptions(options...)
	if opts.Offset < 0 || opts.Length < 0 {
		return nil, storage.ObjectInfo{}, fmt.Errorf("get %s: negative offset or length: %w", key, storage.ErrInvalidRange)
	}
	input := &s3.GetObjectInput{Bucket: &b.bucket, Key: &key}
	if opts.Offset > 0 || opts.Length > 0 {
		r := "bytes=" + strconv.FormatInt(opts.Offset, 10) + "-"
		if opts.Length > 0 {
			r += strconv.FormatInt(opts.Offset+opts.Length-1, 10)
		}
		input.Range = &r
	}
	out, err := b.client.GetObject(ctx, input)
	if err != nil {
		return nil, storage.ObjectInfo{}, fmt.Errorf("get %s: %w", key, mapError(err))
	}
	size := aws.ToInt64(out.ContentLength)
	if total, ok := rangeTotal(aws.ToString(out.ContentRange)); ok {
		size = total
	} else if input.Range != nil {
		// The store ignored the range and sent the whole object.
		_ = out.Body.Close()
		return nil, storage.ObjectInfo{}, fmt.Errorf("get %s: store ignored the range %s", key, *input.Range)
	}
	return out.Body, storage.ObjectInfo{
		Key:          key,
		Size:         size,
		Version:      version(out.ETag),
		LastModified: aws.ToTime(out.LastModified),
		ContentType:  aws.ToString(out.ContentType),
	}, nil
}

// Head describes an object.
func (b *Bucket) Head(ctx context.Context, key string) (storage.ObjectInfo, error) {
	out, err := b.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &b.bucket, Key: &key})
	if err != nil {
		return storage.ObjectInfo{}, fmt.Errorf("head %s: %w", key, mapError(err))
	}
	return storage.ObjectInfo{
		Key:          key,
		Size:         aws.ToInt64(out.ContentLength),
		Version:      version(out.ETag),
		LastModified: aws.ToTime(out.LastModified),
		ContentType:  aws.ToString(out.ContentType),
		Metadata:     out.Metadata,
	}, nil
}

// Put writes an object. Objects of known size up to 5 GiB take one
// PutObject request, as do those of unknown size under 16 MiB. Others take
// a multipart upload. Its ObjectInfo has no LastModified, which S3 doesn't
// return.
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
	var info storage.ObjectInfo
	var err error
	switch {
	case size >= 0 && size <= maxPutObjectSize:
		info, err = b.putObject(ctx, key, body, size, opts)
	case size >= 0:
		info, err = b.putMultipart(ctx, key, body, size, nil, opts)
	default:
		// Read a part to see whether the body needs more than one.
		buf := make([]byte, partSize)
		n, readErr := io.ReadFull(body, buf)
		switch {
		case errors.Is(readErr, io.EOF) || errors.Is(readErr, io.ErrUnexpectedEOF):
			info, err = b.putObject(ctx, key, bytes.NewReader(buf[:n]), int64(n), opts)
		case readErr != nil:
			err = fmt.Errorf("reading body: %w", readErr)
		default:
			info, err = b.putMultipart(ctx, key, body, -1, buf, opts)
		}
	}
	if err != nil {
		return storage.ObjectInfo{}, fmt.Errorf("put %s: %w", key, err)
	}
	return info, nil
}

// putObject writes an object of known size with one PutObject request.
func (b *Bucket) putObject(ctx context.Context, key string, body io.Reader, size int64, opts storage.PutOptions) (storage.ObjectInfo, error) {
	input := &s3.PutObjectInput{
		Bucket:               &b.bucket,
		Key:                  &key,
		Body:                 body,
		ContentLength:        &size,
		ContentType:          optional(opts.ContentType),
		Metadata:             opts.Metadata,
		IfMatch:              optional(string(opts.IfMatch)),
		StorageClass:         b.class,
		ServerSideEncryption: b.sse,
		SSEKMSKeyId:          b.kmsKeyID,
	}
	if opts.IfNotExist {
		input.IfNoneMatch = aws.String("*")
	}
	var optFns []func(*s3.Options)
	if opts.IfMatch != "" || opts.IfNotExist {
		optFns = append(optFns, noRetries)
	}
	if _, ok := body.(io.ReadSeeker); !ok {
		// The SDK must seek a body to sign it, retry it or add a
		// checksum, so send any other body unsigned and unretried.
		optFns = append(optFns, unseekable)
	}
	out, err := b.client.PutObject(ctx, input, optFns...)
	if err != nil {
		return storage.ObjectInfo{}, conditionalError(err, opts.IfMatch)
	}
	return storage.ObjectInfo{
		Key:         key,
		Size:        size,
		Version:     version(out.ETag),
		ContentType: opts.ContentType,
		Metadata:    maps.Clone(opts.Metadata),
	}, nil
}

// putMultipart writes an object with a multipart upload, buffering one part
// at a time. size is the body's length, or -1 if it's unknown, when first
// is the body's first part, already read. The upload's conditions apply
// when it completes, and it's aborted if anything fails.
func (b *Bucket) putMultipart(ctx context.Context, key string, body io.Reader, size int64, first []byte, opts storage.PutOptions) (storage.ObjectInfo, error) {
	part := partSizeFor(size)
	created, err := b.client.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{
		Bucket:               &b.bucket,
		Key:                  &key,
		ContentType:          optional(opts.ContentType),
		Metadata:             opts.Metadata,
		StorageClass:         b.class,
		ServerSideEncryption: b.sse,
		SSEKMSKeyId:          b.kmsKeyID,
	}, checksumsWhenRequired)
	if err != nil {
		return storage.ObjectInfo{}, fmt.Errorf("starting multipart upload: %w", mapError(err))
	}
	upload := created.UploadId
	completed := false
	defer func() {
		if completed {
			return
		}
		// If the abort fails too, the parts stay until a lifecycle rule
		// removes them.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), abortTimeout)
		defer cancel()
		_, _ = b.client.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{Bucket: &b.bucket, Key: &key, UploadId: upload})
	}()

	var parts []types.CompletedPart
	var total int64
	buf := first
	for n := int32(1); ; n++ {
		data := buf
		if n > 1 || first == nil {
			if buf == nil {
				buf = make([]byte, part)
			}
			want := part
			if size >= 0 {
				want = min(part, size-total)
			}
			if want == 0 {
				break
			}
			read, err := io.ReadFull(body, buf[:want])
			switch {
			case size < 0 && (errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)):
				// The body ended.
			case errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF):
				return storage.ObjectInfo{}, fmt.Errorf("body has %d bytes, expected %d", total+int64(read), size)
			case err != nil:
				return storage.ObjectInfo{}, fmt.Errorf("reading body: %w", err)
			}
			if read == 0 {
				break
			}
			data = buf[:read]
		}
		if n > maxParts {
			return storage.ObjectInfo{}, fmt.Errorf("body is larger than the %d bytes %d parts hold; pass its size", int64(maxParts)*part, maxParts)
		}
		out, err := b.client.UploadPart(ctx, &s3.UploadPartInput{
			Bucket:        &b.bucket,
			Key:           &key,
			UploadId:      upload,
			PartNumber:    aws.Int32(n),
			Body:          bytes.NewReader(data),
			ContentLength: aws.Int64(int64(len(data))),
		}, checksumsWhenRequired)
		if err != nil {
			return storage.ObjectInfo{}, fmt.Errorf("uploading part %d: %w", n, mapError(err))
		}
		parts = append(parts, types.CompletedPart{ETag: out.ETag, PartNumber: aws.Int32(n)})
		total += int64(len(data))
		if int64(len(data)) < part {
			break // Only the last part is short.
		}
	}

	input := &s3.CompleteMultipartUploadInput{
		Bucket:          &b.bucket,
		Key:             &key,
		UploadId:        upload,
		MultipartUpload: &types.CompletedMultipartUpload{Parts: parts},
		IfMatch:         optional(string(opts.IfMatch)),
	}
	if opts.IfNotExist {
		input.IfNoneMatch = aws.String("*")
	}
	// A retry of a completion that succeeded would fail, so never retry.
	out, err := b.client.CompleteMultipartUpload(ctx, input, noRetries, checksumsWhenRequired)
	if err != nil {
		return storage.ObjectInfo{}, conditionalError(err, opts.IfMatch)
	}
	completed = true
	return storage.ObjectInfo{
		Key:         key,
		Size:        total,
		Version:     version(out.ETag),
		ContentType: opts.ContentType,
		Metadata:    maps.Clone(opts.Metadata),
	}, nil
}

// partSizeFor returns the part size for a multipart upload of size bytes,
// or of unknown size if size is negative: partSize, unless the object
// needs larger parts to fit in maxParts.
func partSizeFor(size int64) int64 {
	if size < 0 {
		return partSize
	}
	return max(partSize, (size+maxParts-1)/maxParts)
}

// Delete deletes an object.
func (b *Bucket) Delete(ctx context.Context, key string, options ...storage.DeleteOption) error {
	opts := storage.NewDeleteOptions(options...)
	input := &s3.DeleteObjectInput{Bucket: &b.bucket, Key: &key, IfMatch: optional(string(opts.IfMatch))}
	var optFns []func(*s3.Options)
	if opts.IfMatch != "" {
		optFns = append(optFns, noRetries)
	}
	if _, err := b.client.DeleteObject(ctx, input, optFns...); err != nil {
		return fmt.Errorf("delete %s: %w", key, conditionalError(err, opts.IfMatch))
	}
	return nil
}

// List returns one page of objects.
func (b *Bucket) List(ctx context.Context, prefix string, options ...storage.ListOption) (storage.ListPage, error) {
	opts := storage.NewListOptions(options...)
	input := &s3.ListObjectsV2Input{
		Bucket:            &b.bucket,
		Prefix:            optional(prefix),
		Delimiter:         optional(opts.Delimiter),
		ContinuationToken: optional(opts.PageToken),
	}
	if opts.Limit > 0 {
		input.MaxKeys = aws.Int32(int32(min(opts.Limit, maxListKeys)))
	}
	out, err := b.client.ListObjectsV2(ctx, input)
	if err != nil {
		return storage.ListPage{}, fmt.Errorf("list %s: %w", prefix, mapError(err))
	}
	page := storage.ListPage{Objects: make([]storage.ObjectInfo, 0, len(out.Contents))}
	for _, obj := range out.Contents {
		page.Objects = append(page.Objects, storage.ObjectInfo{
			Key:          aws.ToString(obj.Key),
			Size:         aws.ToInt64(obj.Size),
			Version:      version(obj.ETag),
			LastModified: aws.ToTime(obj.LastModified),
		})
	}
	for _, p := range out.CommonPrefixes {
		page.Prefixes = append(page.Prefixes, aws.ToString(p.Prefix))
	}
	if aws.ToBool(out.IsTruncated) {
		page.NextPageToken = aws.ToString(out.NextContinuationToken)
	}
	return page, nil
}

// Copy copies src to dst within the bucket with one CopyObject request, so
// src is limited to S3's 5 GiB.
func (b *Bucket) Copy(ctx context.Context, dst, src string, options ...storage.CopyOption) (storage.ObjectInfo, error) {
	opts := storage.NewCopyOptions(options...)
	if opts.IfMatch != "" && opts.IfNotExist {
		return storage.ObjectInfo{}, fmt.Errorf("copy %s to %s: IfMatch and IfNotExist can't both be set", src, dst)
	}
	input := &s3.CopyObjectInput{
		Bucket:     &b.bucket,
		Key:        &dst,
		CopySource: aws.String(url.PathEscape(b.bucket + "/" + src)),
		IfMatch:    optional(string(opts.IfMatch)),
		// The copy keeps src's content type and metadata, but takes the
		// storage class and encryption from the request.
		StorageClass:         b.class,
		ServerSideEncryption: b.sse,
		SSEKMSKeyId:          b.kmsKeyID,
	}
	if opts.IfNotExist {
		input.IfNoneMatch = aws.String("*")
	}
	var optFns []func(*s3.Options)
	if opts.IfMatch != "" || opts.IfNotExist {
		optFns = append(optFns, noRetries)
	}
	out, err := b.client.CopyObject(ctx, input, optFns...)
	if err != nil {
		err = mapError(err)
		// S3 reports a missing source and, with IfMatch, a missing
		// destination the same way.
		if errors.Is(err, storage.ErrNotFound) && opts.IfMatch != "" {
			if _, headErr := b.Head(ctx, src); headErr == nil {
				err = fmt.Errorf("destination doesn't exist: %w", storage.ErrPreconditionFailed)
			}
		}
		return storage.ObjectInfo{}, fmt.Errorf("copy %s to %s: %w", src, dst, err)
	}
	if out.CopyObjectResult == nil {
		return storage.ObjectInfo{}, fmt.Errorf("copy %s to %s: response has no result", src, dst)
	}
	info := storage.ObjectInfo{
		Key:          dst,
		Version:      version(out.CopyObjectResult.ETag),
		LastModified: aws.ToTime(out.CopyObjectResult.LastModified),
	}
	// CopyObject doesn't return the size, so read it. If the version has
	// changed, a later write has already replaced the copy, so leave it.
	if head, err := b.Head(ctx, dst); err == nil && head.Version == info.Version {
		info.Size, info.ContentType, info.Metadata = head.Size, head.ContentType, head.Metadata
	}
	return info, nil
}

// DeleteBatch deletes keys with DeleteObjects requests of up to 1000 keys.
func (b *Bucket) DeleteBatch(ctx context.Context, keys []string) error {
	errs := make(map[string]error)
	for chunk := range slices.Chunk(keys, deleteBatchSize) {
		objects := make([]types.ObjectIdentifier, 0, len(chunk))
		for _, key := range chunk {
			objects = append(objects, types.ObjectIdentifier{Key: aws.String(key)})
		}
		out, err := b.client.DeleteObjects(ctx, &s3.DeleteObjectsInput{
			Bucket: &b.bucket,
			Delete: &types.Delete{Objects: objects, Quiet: aws.Bool(true)},
		})
		if err != nil {
			for _, key := range chunk {
				errs[key] = mapError(err)
			}
			continue
		}
		for _, e := range out.Errors {
			errs[aws.ToString(e.Key)] = fmt.Errorf("%s: %s", aws.ToString(e.Code), aws.ToString(e.Message))
		}
	}
	if len(errs) > 0 {
		return &storage.BatchDeleteError{Errs: errs}
	}
	return nil
}

// mapError wraps err with the storage error it means, if any.
func mapError(err error) error {
	var apiErr smithy.APIError
	code := ""
	if errors.As(err, &apiErr) {
		code = apiErr.ErrorCode()
	}
	var respErr *smithyhttp.ResponseError
	status := 0
	if errors.As(err, &respErr) {
		status = respErr.HTTPStatusCode()
	}
	switch {
	case code == "NoSuchBucket":
		return fmt.Errorf("%w: %w", storage.ErrBucketNotFound, err)
	case code == "NoSuchKey" || (code == "NotFound" && status == http.StatusNotFound):
		return fmt.Errorf("%w: %w", storage.ErrNotFound, err)
	case code == "PreconditionFailed" || status == http.StatusPreconditionFailed:
		return fmt.Errorf("%w: %w", storage.ErrPreconditionFailed, err)
	case code == "ConditionalRequestConflict":
		return fmt.Errorf("%w: %w", storage.ErrConflict, err)
	case code == "InvalidRange" || status == http.StatusRequestedRangeNotSatisfiable:
		return fmt.Errorf("%w: %w", storage.ErrInvalidRange, err)
	}
	return err
}

// conditionalError maps the error from a write, which with ifMatch set
// reports a missing object as not found rather than as a failed condition.
func conditionalError(err error, ifMatch storage.Version) error {
	mapped := mapError(err)
	if ifMatch != "" && errors.Is(mapped, storage.ErrNotFound) {
		return fmt.Errorf("object doesn't exist: %w: %w", storage.ErrPreconditionFailed, err)
	}
	return mapped
}

// version returns the Version for an ETag, quoting it if needed. S3 always
// quotes ETags, but some S3-compatible stores leave them unquoted in some
// responses, such as SeaweedFS in CopyObject results.
func version(etag *string) storage.Version {
	s := aws.ToString(etag)
	if s == "" || strings.HasPrefix(s, `"`) || strings.HasPrefix(s, `W/"`) {
		return storage.Version(s)
	}
	return storage.Version(`"` + s + `"`)
}

// rangeTotal returns the object size from a Content-Range header such as
// "bytes 0-9/10".
func rangeTotal(contentRange string) (int64, bool) {
	_, total, ok := strings.Cut(contentRange, "/")
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseInt(total, 10, 64)
	return n, err == nil
}

// noRetries turns off SDK retries, so a conditional write that succeeded
// isn't retried and reported as a failed condition.
func noRetries(o *s3.Options) {
	o.Retryer = aws.NopRetryer{}
}

// unseekable sends a body the SDK can't rewind: unsigned, without a
// checksum and without retries, all of which need to reread it.
func unseekable(o *s3.Options) {
	o.Retryer = aws.NopRetryer{}
	o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
	o.APIOptions = append(o.APIOptions, v4.SwapComputePayloadSHA256ForUnsignedPayloadMiddleware)
}

// checksumsWhenRequired adds checksums only to requests that need them.
// Multipart uploads are signed, which already protects each part, and
// S3-compatible stores differ in which multipart checksums they accept.
func checksumsWhenRequired(o *s3.Options) {
	o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
}

// optional returns a pointer to s, or nil if s is empty, for optional SDK fields.
func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
