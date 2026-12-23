// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package openbao

import (
	"cmp"
	"context"
	"fmt"
	"os"

	"github.com/podplane/adapters/internal/secrets/vaultkvv2"
	"github.com/podplane/adapters/secrets"
)

// Config configures a Store. Empty fields default to the environment
// variables the bao CLI reads.
type Config struct {
	// Address is the server's URL, such as https://openbao.example:8200.
	// It defaults to BAO_ADDR.
	Address string `json:"address"`
	// MountPath is the KV version 2 engine's mount path. It defaults to
	// "secret".
	MountPath string `json:"mount_path"`
	// Namespace is the namespace to use, if any. It defaults to
	// BAO_NAMESPACE.
	Namespace string `json:"namespace"`
	// CACert is a PEM file of CA certificates to trust, for servers that
	// aren't signed by a public CA. It defaults to BAO_CACERT.
	CACert string `json:"ca_cert"`
	// Token authenticates requests. It defaults to BAO_TOKEN, and is never
	// read from configuration files.
	Token string `json:"-"`
}

// Store is a secrets.Archiver backed by OpenBao.
type Store struct {
	kv *vaultkvv2.Store
}

var _ secrets.Archiver = (*Store)(nil)

// PortableNames maps secret names to KV paths, which are the same.
var PortableNames = secrets.NameMapping{Separator: "/"}

// New returns a Store for cfg.
func New(cfg Config) (*Store, error) {
	s, err := vaultkvv2.New(vaultkvv2.Config{
		Address:   cmp.Or(cfg.Address, os.Getenv("BAO_ADDR")),
		MountPath: cfg.MountPath,
		Namespace: cmp.Or(cfg.Namespace, os.Getenv("BAO_NAMESPACE")),
		CACert:    cmp.Or(cfg.CACert, os.Getenv("BAO_CACERT")),
		Token:     cmp.Or(cfg.Token, os.Getenv("BAO_TOKEN")),
	})
	if err != nil {
		return nil, fmt.Errorf("openbao: %w", err)
	}
	return &Store{kv: s}, nil
}

// Get returns a secret's current version.
// Read with secrets.Binary, it decodes a binary value's base64.
func (s *Store) Get(ctx context.Context, name string, opts ...secrets.ReadOption) (secrets.Secret, error) {
	return s.kv.Get(ctx, name, opts...)
}

// GetVersion returns one version of a secret. Versions are numbered from 1.
// Read with secrets.Binary, it decodes a binary value's base64.
func (s *Store) GetVersion(ctx context.Context, name, version string, opts ...secrets.ReadOption) (secrets.Secret, error) {
	return s.kv.GetVersion(ctx, name, version, opts...)
}

// Create creates a secret. Binary values are stored as base64.
func (s *Store) Create(ctx context.Context, name string, value []byte, opts ...secrets.WriteOption) (secrets.SecretInfo, error) {
	return s.kv.Create(ctx, name, value, opts...)
}

// Update writes an existing secret's new version. Binary values are stored
// as base64.
func (s *Store) Update(ctx context.Context, name string, value []byte, opts ...secrets.WriteOption) (secrets.SecretInfo, error) {
	return s.kv.Update(ctx, name, value, opts...)
}

// Archive soft-deletes a secret's current version.
func (s *Store) Archive(ctx context.Context, name string) error {
	return s.kv.Archive(ctx, name)
}

// Restore undeletes a secret's current version.
func (s *Store) Restore(ctx context.Context, name string) error {
	return s.kv.Restore(ctx, name)
}

// Destroy deletes a secret's metadata and all its versions.
func (s *Store) Destroy(ctx context.Context, name string) error {
	return s.kv.Destroy(ctx, name)
}

// List returns the secrets whose names start with prefix.
func (s *Store) List(ctx context.Context, prefix string) ([]secrets.Entry, error) {
	return s.kv.List(ctx, prefix)
}
