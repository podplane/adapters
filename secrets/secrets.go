// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package secrets

import (
	"context"
	"errors"
	"time"
)

var (
	// ErrNotFound means the secret, or the version asked for, doesn't
	// exist.
	ErrNotFound = errors.New("secret not found")

	// ErrAlreadyExists means Create found the secret already exists, so
	// nothing was written.
	ErrAlreadyExists = errors.New("secret already exists")

	// ErrArchived means the secret is archived, so it can't be read or
	// written until it's restored or destroyed.
	ErrArchived = errors.New("secret is archived; restore it, or destroy it before creating a new value")

	// ErrActive means Destroy found the secret active, on a provider that
	// only destroys archived secrets.
	ErrActive = errors.New("secret is active; archive it before destroy")

	// ErrArchiveUnsupported means the provider can't archive secrets.
	ErrArchiveUnsupported = errors.New("archive delete is not supported by this provider; use destroy instead")

	// ErrRestoreUnsupported means the provider can't restore secrets.
	ErrRestoreUnsupported = errors.New("restore is not supported by this provider")

	// ErrInvalidValue means the value can't be written, such as text that
	// isn't valid UTF-8, or can't be read as binary because it isn't
	// base64.
	ErrInvalidValue = errors.New("invalid secret value")
)

// Secret is one version of a secret.
type Secret struct {
	Name  string
	Value []byte
	// Version identifies this version. It's opaque: pass it back unchanged
	// to GetVersion.
	Version string
}

// SecretInfo describes a secret version that Create or Update wrote.
type SecretInfo struct {
	Name string
	// Version identifies the new version. It's opaque: pass it back
	// unchanged to GetVersion.
	Version string
}

// ReadOption configures a Get or GetVersion.
type ReadOption interface {
	applyRead(*ReadOptions)
}

// WriteOption configures a Create or Update.
type WriteOption interface {
	applyWrite(*WriteOptions)
}

// Option configures both reads and writes.
type Option interface {
	ReadOption
	WriteOption
}

// ReadOptions are the settings a Get or GetVersion's options make. Adapters
// read them with NewReadOptions.
type ReadOptions struct {
	// Binary is set by Binary.
	Binary bool
}

// WriteOptions are the settings a Create or Update's options make. Adapters
// read them with NewWriteOptions.
type WriteOptions struct {
	// Binary is set by Binary.
	Binary bool
}

// NewReadOptions returns the settings opts make.
func NewReadOptions(opts ...ReadOption) ReadOptions {
	var o ReadOptions
	for _, opt := range opts {
		opt.applyRead(&o)
	}
	return o
}

// NewWriteOptions returns the settings opts make.
func NewWriteOptions(opts ...WriteOption) WriteOptions {
	var o WriteOptions
	for _, opt := range opts {
		opt.applyWrite(&o)
	}
	return o
}

// Binary treats a value as raw bytes rather than UTF-8 text.
//
// On a write, the value can be any bytes. Providers that only hold text
// store it as padded standard base64.
//
// On a read, it returns a value written in binary mode as its original
// bytes, decoding the base64 on text-only providers. Without it, those
// providers return the base64 text, so use it for every value written in
// binary mode. Other providers return the same bytes either way.
func Binary() Option {
	return binary{}
}

// binary is the option Binary returns.
type binary struct{}

// applyRead sets ReadOptions.Binary.
func (binary) applyRead(o *ReadOptions) { o.Binary = true }

// applyWrite sets WriteOptions.Binary.
func (binary) applyWrite(o *WriteOptions) { o.Binary = true }

// Status is a secret's state, as List reports it.
type Status string

const (
	// StatusActive means the secret can be read.
	StatusActive Status = "active"
	// StatusArchived means the secret is archived until it's restored or
	// destroyed.
	StatusArchived Status = "archived"
	// StatusUnknown means the provider listed the secret but looking up
	// its state failed.
	StatusUnknown Status = "unknown"
)

// Entry is a secret that List found.
type Entry struct {
	Name   string
	Status Status
	// RestoreUntil is when an archived secret stops being restorable, if
	// the provider says.
	RestoreUntil time.Time
}

// Store is a secret store.
//
// Methods return errors matching the package's Err values where their
// documentation says so, and ErrInvalidName for a name the provider can't
// hold. Unless using WithNameMapping, single-secret operations take native
// names or, where supported, unversioned resource references. Both Secret
// and SecretInfo return the identifier as supplied. See each provider for
// supported references.
// Other errors wrap the provider's own, so errors.As can still inspect them.
type Store interface {
	// Get returns a secret's current version. It returns ErrNotFound if the
	// secret doesn't exist, ErrArchived if it's archived, and
	// ErrInvalidValue if read with Binary and the value isn't base64.
	Get(ctx context.Context, name string, opts ...ReadOption) (Secret, error)

	// GetVersion returns one version of a secret. It returns ErrNotFound if
	// the secret or that version doesn't exist, ErrArchived if that version
	// is archived, and ErrInvalidValue if read with Binary and the value
	// isn't base64.
	GetVersion(ctx context.Context, name, version string, opts ...ReadOption) (Secret, error)

	// Create creates a secret holding value. It returns ErrAlreadyExists if
	// the secret exists, ErrArchived if it's archived, and ErrInvalidValue
	// if value can't be written.
	Create(ctx context.Context, name string, value []byte, opts ...WriteOption) (SecretInfo, error)

	// Update writes value as an existing secret's new version. It returns
	// ErrNotFound if the secret doesn't exist, ErrArchived if it's
	// archived, and ErrInvalidValue if value can't be written.
	Update(ctx context.Context, name string, value []byte, opts ...WriteOption) (SecretInfo, error)

	// Destroy permanently deletes a secret and all its versions, so it can
	// be created again. It returns ErrNotFound if the secret doesn't exist,
	// and ErrActive if the provider only destroys archived secrets.
	Destroy(ctx context.Context, name string) error

	// List returns the secrets whose names start with prefix, active and
	// archived, in name order. A plain prefix returns plain names from the
	// configured store. Where supported, a resource prefix returns full
	// references that can be passed back to Get.
	List(ctx context.Context, prefix string) ([]Entry, error)
}

// Archiver is a Store that can archive secrets: make them unreadable now,
// but restorable later.
type Archiver interface {
	Store

	// Archive archives a secret. Archiving an archived secret succeeds. It
	// returns ErrNotFound if the secret doesn't exist.
	Archive(ctx context.Context, name string) error

	// Restore makes an archived secret's current version readable again.
	// Restoring an active secret succeeds. It returns ErrNotFound if the
	// secret doesn't exist.
	Restore(ctx context.Context, name string) error
}

// Feature is an optional capability a Store may support.
type Feature int

const (
	// FeatureArchive is archiving and restoring secrets, through Archiver.
	FeatureArchive Feature = iota + 1
)

// Supports reports whether s supports f.
func Supports(s Store, f Feature) bool {
	switch f {
	case FeatureArchive:
		_, ok := s.(Archiver)
		return ok
	}
	return false
}

// Archive archives a secret in s. It returns ErrArchiveUnsupported if s
// isn't an Archiver.
func Archive(ctx context.Context, s Store, name string) error {
	a, ok := s.(Archiver)
	if !ok {
		return ErrArchiveUnsupported
	}
	return a.Archive(ctx, name)
}

// Restore restores an archived secret in s. It returns
// ErrRestoreUnsupported if s isn't an Archiver.
func Restore(ctx context.Context, s Store, name string) error {
	a, ok := s.(Archiver)
	if !ok {
		return ErrRestoreUnsupported
	}
	return a.Restore(ctx, name)
}
