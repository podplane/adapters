// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package coordination

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

var (
	// ErrNotFound means the record doesn't exist.
	ErrNotFound = errors.New("record not found")

	// ErrPreconditionFailed means a write's IfMatch or IfNotExist condition
	// didn't hold, or the store couldn't tell whether it held because
	// another write raced it. Nothing was written; read the record again.
	ErrPreconditionFailed = errors.New("precondition failed")

	// ErrInvalidKey means a key breaks ValidateKey's rules, so nothing was
	// read, written or deleted.
	ErrInvalidKey = errors.New("invalid record key")

	// ErrInvalidValue means a value breaks ValidateValue's rules, so nothing
	// was written.
	ErrInvalidValue = errors.New("invalid record value")
)

// Limits on records, which every provider can hold.
const (
	// MaxKeyLength is a key's most bytes.
	MaxKeyLength = 512
	// MaxSegmentLength is the most bytes in each "/"-separated segment of a
	// key, so FromBucket can store any valid key in buckets that limit file
	// names to 255 bytes. The filesystem provider escapes each byte to at
	// most 3 and adds 1 to directory names: 3 × 84 + 1 = 253.
	MaxSegmentLength = 84
	// MaxValueLength is a value's most bytes.
	MaxValueLength = 64 << 10
)

// Version identifies one version of a record. It's opaque: compare it only
// with versions from the same store, and pass it back unchanged.
type Version string

// Record is one version of a record.
type Record struct {
	Key     string
	Value   []byte
	Version Version
}

// RecordInfo describes a record version that Put wrote.
type RecordInfo struct {
	Key     string
	Version Version
}

// PutOption makes a Put conditional. Giving both IfMatch and IfNotExist is
// an error.
type PutOption interface {
	applyPut(*PutOptions)
}

// PutOptions are the settings a Put's options make. Adapters read them with
// NewPutOptions.
type PutOptions struct {
	// IfMatch is set by IfMatch.
	IfMatch Version
	// IfNotExist is set by IfNotExist.
	IfNotExist bool
}

// NewPutOptions returns the settings opts make. When two set the same
// thing, the later one wins.
func NewPutOptions(opts ...PutOption) PutOptions {
	var o PutOptions
	for _, opt := range opts {
		opt.applyPut(&o)
	}
	return o
}

// IfMatch writes only if the record's current version is v.
func IfMatch(v Version) PutOption {
	return ifMatchOption(v)
}

// IfNotExist writes only if the record doesn't exist.
func IfNotExist() PutOption {
	return ifNotExistOption{}
}

// ifMatchOption is the option IfMatch returns.
type ifMatchOption Version

// applyPut sets PutOptions.IfMatch.
func (v ifMatchOption) applyPut(o *PutOptions) { o.IfMatch = Version(v) }

// ifNotExistOption is the option IfNotExist returns.
type ifNotExistOption struct{}

// applyPut sets PutOptions.IfNotExist.
func (ifNotExistOption) applyPut(o *PutOptions) { o.IfNotExist = true }

// Store is a coordination store. Every implementation must enforce
// Put's conditions atomically, and Get must return the latest
// successful write.
//
// Methods return errors matching ErrNotFound and ErrPreconditionFailed where
// their documentation says so, and ErrInvalidKey or ErrInvalidValue for
// input outside the portable limits. Other errors wrap the provider's own, so
// errors.As can still inspect them.
type Store interface {
	// Get returns a record's current version, or ErrNotFound.
	Get(ctx context.Context, key string) (Record, error)
	// Put writes value as the record's new version and describes it, from
	// the write's own response. It returns ErrPreconditionFailed if its
	// condition doesn't hold.
	Put(ctx context.Context, key string, value []byte, opts ...PutOption) (RecordInfo, error)
	// Delete deletes a record. Deleting one that doesn't exist succeeds.
	Delete(ctx context.Context, key string) error
}

// ValidateKey reports whether key is a valid record key: 1 to MaxKeyLength
// bytes of UTF-8, whose "/"-separated segments are each at most
// MaxSegmentLength bytes. It returns an error matching ErrInvalidKey if
// not.
func ValidateKey(key string) error {
	switch {
	case key == "":
		return fmt.Errorf("%w: key is empty", ErrInvalidKey)
	case len(key) > MaxKeyLength:
		return fmt.Errorf("%w: key is %d bytes, more than %d", ErrInvalidKey, len(key), MaxKeyLength)
	case !utf8.ValidString(key):
		return fmt.Errorf("%w: %q isn't UTF-8", ErrInvalidKey, key)
	}
	for seg := range strings.SplitSeq(key, "/") {
		if len(seg) > MaxSegmentLength {
			return fmt.Errorf("%w: segment %q is %d bytes, more than %d", ErrInvalidKey, seg, len(seg), MaxSegmentLength)
		}
	}
	return nil
}

// ValidateValue reports whether value fits in a record: up to
// MaxValueLength bytes, which may be empty or binary. It returns an error
// matching ErrInvalidValue if not.
func ValidateValue(value []byte) error {
	if len(value) > MaxValueLength {
		return fmt.Errorf("%w: value is %d bytes, more than %d", ErrInvalidValue, len(value), MaxValueLength)
	}
	return nil
}

// ValidatePut reports whether a Put of value at key with opts is valid:
// the key and value are, and opts doesn't set both conditions. Every Store
// calls it before writing.
func ValidatePut(key string, value []byte, opts PutOptions) error {
	if err := ValidateKey(key); err != nil {
		return err
	}
	if err := ValidateValue(value); err != nil {
		return err
	}
	if opts.IfMatch != "" && opts.IfNotExist {
		return errors.New("IfMatch and IfNotExist can't both be set")
	}
	return nil
}
