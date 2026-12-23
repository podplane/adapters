// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package secrets

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// NameMapper converts secret names to a provider's own names and back.
type NameMapper interface {
	// ProviderName returns the provider's name for name. It returns an
	// error matching ErrInvalidName if name can't be mapped.
	ProviderName(name string) (string, error)
	// ProviderPrefix returns the provider's form of a List prefix, which
	// needn't be a valid name, such as "prod/" or "prod/db-".
	ProviderPrefix(prefix string) string
	// Name returns the secret name for a provider's name, and false if it
	// has none, such as for a secret another tool created.
	Name(providerName string) (string, bool)
}

// NameMapping is a NameMapper that validates names with ValidateName,
// then writes each "/" as Separator, after Lead. For example, Lead "/" and
// Separator "/" map a/b to /a/b, and Separator "_" maps it to a_b.
type NameMapping struct {
	// Lead starts every provider name, such as "/".
	Lead string
	// Separator replaces each "/" in a name. It mustn't be empty, and if
	// it isn't "/", it mustn't be something a name segment can contain,
	// such as a single "-".
	Separator string
	// MaxLength is the most bytes a provider name can have, or 0 for no
	// limit beyond MaxNameLength.
	MaxLength int
}

// ProviderName returns Lead followed by name with each "/" as Separator.
func (m NameMapping) ProviderName(name string) (string, error) {
	if err := ValidateName(name); err != nil {
		return "", err
	}
	providerName := m.ProviderPrefix(name)
	if m.MaxLength > 0 && len(providerName) > m.MaxLength {
		return "", fmt.Errorf("%w: %q is %q at the provider, which is longer than its %d bytes", ErrInvalidName, name, providerName, m.MaxLength)
	}
	return providerName, nil
}

// ProviderPrefix returns Lead followed by prefix with each "/" as
// Separator.
func (m NameMapping) ProviderPrefix(prefix string) string {
	return m.Lead + strings.ReplaceAll(prefix, "/", m.Separator)
}

// Name reverses ProviderName, reporting false for a provider name that
// ProviderName wouldn't return.
func (m NameMapping) Name(providerName string) (string, bool) {
	rest, ok := strings.CutPrefix(providerName, m.Lead)
	if !ok {
		return "", false
	}
	name := strings.ReplaceAll(rest, m.Separator, "/")
	mapped, err := m.ProviderName(name)
	return name, err == nil && mapped == providerName
}

// WithNameMapping returns a Store that takes and returns secret names,
// converting them to s's own names with m. It validates names before any
// request, and its List skips provider names m can't map back. If s is an
// Archiver, so is the Store it returns.
func WithNameMapping(s Store, m NameMapper) Store {
	mapped := &mappedStore{store: s, names: m}
	if a, ok := s.(Archiver); ok {
		return &mappedArchiver{mappedStore: mapped, archiver: a}
	}
	return mapped
}

// mappedStore is the Store WithNameMapping returns for a Store that can't
// archive.
type mappedStore struct {
	store Store
	names NameMapper
}

// Get returns a secret's current version.
func (s *mappedStore) Get(ctx context.Context, name string, opts ...ReadOption) (Secret, error) {
	id, err := s.names.ProviderName(name)
	if err != nil {
		return Secret{}, fmt.Errorf("get: %w", err)
	}
	secret, err := s.store.Get(ctx, id, opts...)
	if err != nil {
		return Secret{}, err
	}
	secret.Name = name
	return secret, nil
}

// GetVersion returns one version of a secret.
func (s *mappedStore) GetVersion(ctx context.Context, name, version string, opts ...ReadOption) (Secret, error) {
	id, err := s.names.ProviderName(name)
	if err != nil {
		return Secret{}, fmt.Errorf("get: %w", err)
	}
	secret, err := s.store.GetVersion(ctx, id, version, opts...)
	if err != nil {
		return Secret{}, err
	}
	secret.Name = name
	return secret, nil
}

// Create creates a secret.
func (s *mappedStore) Create(ctx context.Context, name string, value []byte, opts ...WriteOption) (SecretInfo, error) {
	id, err := s.names.ProviderName(name)
	if err != nil {
		return SecretInfo{}, fmt.Errorf("create: %w", err)
	}
	info, err := s.store.Create(ctx, id, value, opts...)
	if err != nil {
		return SecretInfo{}, err
	}
	info.Name = name
	return info, nil
}

// Update writes an existing secret's new version.
func (s *mappedStore) Update(ctx context.Context, name string, value []byte, opts ...WriteOption) (SecretInfo, error) {
	id, err := s.names.ProviderName(name)
	if err != nil {
		return SecretInfo{}, fmt.Errorf("update: %w", err)
	}
	info, err := s.store.Update(ctx, id, value, opts...)
	if err != nil {
		return SecretInfo{}, err
	}
	info.Name = name
	return info, nil
}

// Destroy permanently deletes a secret.
func (s *mappedStore) Destroy(ctx context.Context, name string) error {
	id, err := s.names.ProviderName(name)
	if err != nil {
		return fmt.Errorf("destroy: %w", err)
	}
	return s.store.Destroy(ctx, id)
}

// List returns the secrets whose names start with prefix, in name order.
func (s *mappedStore) List(ctx context.Context, prefix string) ([]Entry, error) {
	found, err := s.store.List(ctx, s.names.ProviderPrefix(prefix))
	if err != nil {
		return nil, err
	}
	// A provider prefix can match names whose mapped form doesn't start
	// with prefix, such as a--b for prefix a- when "/" is "--".
	var entries []Entry
	for _, e := range found {
		if name, ok := s.names.Name(e.Name); ok && strings.HasPrefix(name, prefix) {
			e.Name = name
			entries = append(entries, e)
		}
	}
	// Mapping can change the order, such as "_" sorting after letters
	// where "/" sorts before them.
	slices.SortFunc(entries, func(a, b Entry) int { return strings.Compare(a.Name, b.Name) })
	return entries, nil
}

// mappedArchiver is the Store WithNameMapping returns for an Archiver.
type mappedArchiver struct {
	*mappedStore
	archiver Archiver
}

// Archive archives a secret.
func (s *mappedArchiver) Archive(ctx context.Context, name string) error {
	id, err := s.names.ProviderName(name)
	if err != nil {
		return fmt.Errorf("archive: %w", err)
	}
	return s.archiver.Archive(ctx, id)
}

// Restore restores an archived secret.
func (s *mappedArchiver) Restore(ctx context.Context, name string) error {
	id, err := s.names.ProviderName(name)
	if err != nil {
		return fmt.Errorf("restore: %w", err)
	}
	return s.archiver.Restore(ctx, id)
}
