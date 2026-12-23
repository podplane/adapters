// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package memory

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/podplane/adapters/secrets"
)

// Store is an in-memory secrets.Archiver. The zero value is an empty store
// ready to use, and it's safe for concurrent use. Versions are numbered from
// 1 for each secret, and values are stored as given, binary or not.
type Store struct {
	mu      sync.Mutex
	secrets map[string]*secret
}

// secret is one stored secret.
type secret struct {
	versions [][]byte // Oldest first.
	archived bool
}

var _ secrets.Archiver = (*Store)(nil)

// PortableNames maps secret names to the store's names, which are the same.
var PortableNames = secrets.NameMapping{Separator: "/"}

// Get returns a secret's current version. Values are returned as stored,
// so read options have no effect.
func (s *Store) Get(ctx context.Context, name string, _ ...secrets.ReadOption) (secrets.Secret, error) {
	if err := validate(ctx, "get", name); err != nil {
		return secrets.Secret{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sec, err := s.active("get", name)
	if err != nil {
		return secrets.Secret{}, err
	}
	return sec.version(name, len(sec.versions)), nil
}

// GetVersion returns one version of a secret. Values are returned as
// stored, so read options have no effect.
func (s *Store) GetVersion(ctx context.Context, name, version string, _ ...secrets.ReadOption) (secrets.Secret, error) {
	if err := validate(ctx, "get", name); err != nil {
		return secrets.Secret{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sec, err := s.active("get", name)
	if err != nil {
		return secrets.Secret{}, err
	}
	n, err := strconv.Atoi(version)
	if err != nil || n < 1 || n > len(sec.versions) {
		return secrets.Secret{}, fmt.Errorf("get %s version %s: %w", name, version, secrets.ErrNotFound)
	}
	return sec.version(name, n), nil
}

// Create creates a secret.
func (s *Store) Create(ctx context.Context, name string, value []byte, options ...secrets.WriteOption) (secrets.SecretInfo, error) {
	opts := secrets.NewWriteOptions(options...)
	if err := validateWrite(ctx, "create", name, value, opts); err != nil {
		return secrets.SecretInfo{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch sec := s.secrets[name]; {
	case sec == nil:
	case sec.archived:
		return secrets.SecretInfo{}, fmt.Errorf("create %s: %w", name, secrets.ErrArchived)
	default:
		return secrets.SecretInfo{}, fmt.Errorf("create %s: %w", name, secrets.ErrAlreadyExists)
	}
	if s.secrets == nil {
		s.secrets = make(map[string]*secret)
	}
	s.secrets[name] = &secret{versions: [][]byte{bytes.Clone(value)}}
	return secrets.SecretInfo{Name: name, Version: "1"}, nil
}

// Update writes an existing secret's new version.
func (s *Store) Update(ctx context.Context, name string, value []byte, options ...secrets.WriteOption) (secrets.SecretInfo, error) {
	opts := secrets.NewWriteOptions(options...)
	if err := validateWrite(ctx, "update", name, value, opts); err != nil {
		return secrets.SecretInfo{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sec, err := s.active("update", name)
	if err != nil {
		return secrets.SecretInfo{}, err
	}
	sec.versions = append(sec.versions, bytes.Clone(value))
	return secrets.SecretInfo{Name: name, Version: strconv.Itoa(len(sec.versions))}, nil
}

// Archive archives a secret.
func (s *Store) Archive(ctx context.Context, name string) error {
	return s.setArchived(ctx, "archive", name, true)
}

// Restore restores an archived secret.
func (s *Store) Restore(ctx context.Context, name string) error {
	return s.setArchived(ctx, "restore", name, false)
}

// setArchived archives or restores a secret. op names the caller in errors.
func (s *Store) setArchived(ctx context.Context, op, name string, archived bool) error {
	if err := validate(ctx, op, name); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sec, ok := s.secrets[name]
	if !ok {
		return fmt.Errorf("%s %s: %w", op, name, secrets.ErrNotFound)
	}
	sec.archived = archived
	return nil
}

// Destroy deletes a secret and all its versions.
func (s *Store) Destroy(ctx context.Context, name string) error {
	if err := validate(ctx, "destroy", name); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.secrets[name]; !ok {
		return fmt.Errorf("destroy %s: %w", name, secrets.ErrNotFound)
	}
	delete(s.secrets, name)
	return nil
}

// List returns the secrets whose names start with prefix.
func (s *Store) List(ctx context.Context, prefix string) ([]secrets.Entry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var entries []secrets.Entry
	for name, sec := range s.secrets {
		if strings.HasPrefix(name, prefix) {
			status := secrets.StatusActive
			if sec.archived {
				status = secrets.StatusArchived
			}
			entries = append(entries, secrets.Entry{Name: name, Status: status})
		}
	}
	slices.SortFunc(entries, func(a, b secrets.Entry) int { return strings.Compare(a.Name, b.Name) })
	return entries, nil
}

// active returns the named secret if it exists and isn't archived. The
// caller must hold s.mu. op names the caller in errors.
func (s *Store) active(op, name string) (*secret, error) {
	sec, ok := s.secrets[name]
	switch {
	case !ok:
		return nil, fmt.Errorf("%s %s: %w", op, name, secrets.ErrNotFound)
	case sec.archived:
		return nil, fmt.Errorf("%s %s: %w", op, name, secrets.ErrArchived)
	}
	return sec, nil
}

// version returns version n, counting from 1.
func (sec *secret) version(name string, n int) secrets.Secret {
	return secrets.Secret{Name: name, Value: bytes.Clone(sec.versions[n-1]), Version: strconv.Itoa(n)}
}

// validate checks a request's name, which any non-empty string is, and its
// context. op names the caller in errors.
func validate(ctx context.Context, op, name string) error {
	if name == "" {
		return fmt.Errorf("%s: %w: name is empty", op, secrets.ErrInvalidName)
	}
	return ctx.Err()
}

// validateWrite checks a write's name, value and context. op names the
// caller in errors.
func validateWrite(ctx context.Context, op, name string, value []byte, opts secrets.WriteOptions) error {
	if err := validate(ctx, op, name); err != nil {
		return err
	}
	if !opts.Binary && !utf8.Valid(value) {
		return fmt.Errorf("%s %s: text must be valid UTF-8: %w", op, name, secrets.ErrInvalidValue)
	}
	return nil
}
