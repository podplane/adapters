// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package storage

// GetOption configures a Get.
type GetOption interface {
	applyGet(*GetOptions)
}

// PutOption configures a Put.
type PutOption interface {
	applyPut(*PutOptions)
}

// CopyOption configures a Copy.
type CopyOption interface {
	applyCopy(*CopyOptions)
}

// DeleteOption configures a Delete.
type DeleteOption interface {
	applyDelete(*DeleteOptions)
}

// ListOption configures a List.
type ListOption interface {
	applyList(*ListOptions)
}

// WriteCondition makes a Put or Copy conditional.
type WriteCondition interface {
	PutOption
	CopyOption
}

// Condition makes a Put, Copy or Delete conditional.
type Condition interface {
	WriteCondition
	DeleteOption
}

// GetOptions are the settings a Get's options make. Adapters read them with
// NewGetOptions.
type GetOptions struct {
	// Offset and Length are set by Range.
	Offset int64
	Length int64
}

// PutOptions are the settings a Put's options make. Adapters read them with
// NewPutOptions.
type PutOptions struct {
	// ContentType is set by ContentType.
	ContentType string
	// Metadata is set by Metadata.
	Metadata map[string]string
	// IfMatch is set by IfMatch.
	IfMatch Version
	// IfNotExist is set by IfNotExist.
	IfNotExist bool
}

// CopyOptions are the settings a Copy's options make. Adapters read them
// with NewCopyOptions.
type CopyOptions struct {
	// IfMatch is set by IfMatch.
	IfMatch Version
	// IfNotExist is set by IfNotExist.
	IfNotExist bool
}

// DeleteOptions are the settings a Delete's options make. Adapters read them
// with NewDeleteOptions.
type DeleteOptions struct {
	// IfMatch is set by IfMatch.
	IfMatch Version
}

// ListOptions are the settings a List's options make. Adapters read them
// with NewListOptions.
type ListOptions struct {
	// Delimiter is set by Delimiter.
	Delimiter string
	// PageToken is set by PageToken.
	PageToken string
	// Limit is set by Limit. Zero lets the provider choose, usually 1000.
	Limit int
}

// NewGetOptions returns the settings opts make.
func NewGetOptions(opts ...GetOption) GetOptions {
	var o GetOptions
	for _, opt := range opts {
		opt.applyGet(&o)
	}
	return o
}

// NewPutOptions returns the settings opts make.
func NewPutOptions(opts ...PutOption) PutOptions {
	var o PutOptions
	for _, opt := range opts {
		opt.applyPut(&o)
	}
	return o
}

// NewCopyOptions returns the settings opts make.
func NewCopyOptions(opts ...CopyOption) CopyOptions {
	var o CopyOptions
	for _, opt := range opts {
		opt.applyCopy(&o)
	}
	return o
}

// NewDeleteOptions returns the settings opts make.
func NewDeleteOptions(opts ...DeleteOption) DeleteOptions {
	var o DeleteOptions
	for _, opt := range opts {
		opt.applyDelete(&o)
	}
	return o
}

// NewListOptions returns the settings opts make.
func NewListOptions(opts ...ListOption) ListOptions {
	var o ListOptions
	for _, opt := range opts {
		opt.applyList(&o)
	}
	return o
}

// Range reads length bytes from offset. A length of zero reads to the end.
func Range(offset, length int64) GetOption {
	return rangeOption{offset: offset, length: length}
}

// ContentType sets the object's content type.
func ContentType(contentType string) PutOption {
	return contentTypeOption(contentType)
}

// Metadata stores custom metadata with the object, following
// ValidateMetadata's rules.
func Metadata(metadata map[string]string) PutOption {
	return metadataOption(metadata)
}

// IfMatch writes, copies or deletes only if the object's current version is
// v. For a copy, the object is the destination.
func IfMatch(v Version) Condition {
	return ifMatchOption(v)
}

// IfNotExist writes or copies only if no object exists at the key. For a
// copy, the key is the destination.
func IfNotExist() WriteCondition {
	return ifNotExistOption{}
}

// Delimiter, usually "/", groups keys that contain it after the prefix into
// ListPage.Prefixes instead of listing them.
func Delimiter(delimiter string) ListOption {
	return delimiterOption(delimiter)
}

// PageToken continues from a previous page's NextPageToken.
func PageToken(token string) ListOption {
	return pageTokenOption(token)
}

// Limit returns at most n results. Zero lets the provider choose, usually
// 1000.
func Limit(n int) ListOption {
	return limitOption(n)
}

// rangeOption is the option Range returns.
type rangeOption struct{ offset, length int64 }

// applyGet sets GetOptions' range.
func (r rangeOption) applyGet(o *GetOptions) { o.Offset, o.Length = r.offset, r.length }

// contentTypeOption is the option ContentType returns.
type contentTypeOption string

// applyPut sets PutOptions.ContentType.
func (c contentTypeOption) applyPut(o *PutOptions) { o.ContentType = string(c) }

// metadataOption is the option Metadata returns.
type metadataOption map[string]string

// applyPut sets PutOptions.Metadata.
func (m metadataOption) applyPut(o *PutOptions) { o.Metadata = m }

// ifMatchOption is the option IfMatch returns.
type ifMatchOption Version

// applyPut sets PutOptions.IfMatch.
func (v ifMatchOption) applyPut(o *PutOptions) { o.IfMatch = Version(v) }

// applyCopy sets CopyOptions.IfMatch.
func (v ifMatchOption) applyCopy(o *CopyOptions) { o.IfMatch = Version(v) }

// applyDelete sets DeleteOptions.IfMatch.
func (v ifMatchOption) applyDelete(o *DeleteOptions) { o.IfMatch = Version(v) }

// ifNotExistOption is the option IfNotExist returns.
type ifNotExistOption struct{}

// applyPut sets PutOptions.IfNotExist.
func (ifNotExistOption) applyPut(o *PutOptions) { o.IfNotExist = true }

// applyCopy sets CopyOptions.IfNotExist.
func (ifNotExistOption) applyCopy(o *CopyOptions) { o.IfNotExist = true }

// delimiterOption is the option Delimiter returns.
type delimiterOption string

// applyList sets ListOptions.Delimiter.
func (d delimiterOption) applyList(o *ListOptions) { o.Delimiter = string(d) }

// pageTokenOption is the option PageToken returns.
type pageTokenOption string

// applyList sets ListOptions.PageToken.
func (t pageTokenOption) applyList(o *ListOptions) { o.PageToken = string(t) }

// limitOption is the option Limit returns.
type limitOption int

// applyList sets ListOptions.Limit.
func (n limitOption) applyList(o *ListOptions) { o.Limit = int(n) }
