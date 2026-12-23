// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package vaultkvv2

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/podplane/adapters/secrets"
)

// field is the key each secret's value is stored under in its KV data,
// which Podplane's operator and Secrets Store CSI providers also use.
const field = "value"

// Config configures a Store. Its fields have the same meanings as the
// openbao and vault packages' Config.
type Config struct {
	Address   string
	MountPath string
	Namespace string
	CACert    string
	Token     string
}

// Store is a secrets.Archiver backed by a KV version 2 secrets engine.
type Store struct {
	address   string
	mount     string
	namespace string
	token     string
	client    *http.Client
}

var _ secrets.Archiver = (*Store)(nil)

// New returns a Store for cfg, which must already have its defaults
// applied.
func New(cfg Config) (*Store, error) {
	if cfg.Address == "" {
		return nil, errors.New("address is required")
	}
	if cfg.Token == "" {
		return nil, errors.New("token is required")
	}
	mount := strings.Trim(cfg.MountPath, "/")
	if mount == "" {
		mount = "secret"
	}
	client := http.DefaultClient
	if cfg.CACert != "" {
		pem, err := os.ReadFile(cfg.CACert)
		if err != nil {
			return nil, fmt.Errorf("reading CA certificate: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("no certificates found in %s", cfg.CACert)
		}
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
		client = &http.Client{Transport: transport}
	}
	return &Store{
		address:   strings.TrimRight(cfg.Address, "/"),
		mount:     mount,
		namespace: strings.Trim(cfg.Namespace, "/"),
		token:     cfg.Token,
		client:    client,
	}, nil
}

// response is the part of a KV read or write response the Store uses.
type response struct {
	Data struct {
		// Data holds the secret's fields when reading.
		Data map[string]string `json:"data"`
		// Version is the written version when writing.
		Version int `json:"version"`
		// Metadata holds the read version when reading.
		Metadata struct {
			Version int `json:"version"`
		} `json:"metadata"`
	} `json:"data"`
}

// metadata is the part of a KV metadata response the Store uses.
type metadata struct {
	Data struct {
		CurrentVersion int `json:"current_version"`
		Versions       map[string]struct {
			DeletionTime string `json:"deletion_time"`
			Destroyed    bool   `json:"destroyed"`
		} `json:"versions"`
	} `json:"data"`
}

// archived reports whether version, or the current version if it's empty,
// is soft-deleted or destroyed, which the Podplane operator treats as
// archived.
func (m *metadata) archived(version string) bool {
	if version == "" {
		version = strconv.Itoa(m.Data.CurrentVersion)
	}
	v := m.Data.Versions[version]
	return v.Destroyed || v.DeletionTime != ""
}

// Get returns a secret's current version.
func (s *Store) Get(ctx context.Context, name string, options ...secrets.ReadOption) (secrets.Secret, error) {
	opts := secrets.NewReadOptions(options...)
	if err := validPath(name); err != nil {
		return secrets.Secret{}, fmt.Errorf("get: %w", err)
	}
	return s.read(ctx, name, "", opts)
}

// GetVersion returns one version of a secret.
func (s *Store) GetVersion(ctx context.Context, name, version string, options ...secrets.ReadOption) (secrets.Secret, error) {
	opts := secrets.NewReadOptions(options...)
	if err := validPath(name); err != nil {
		return secrets.Secret{}, fmt.Errorf("get: %w", err)
	}
	if n, err := strconv.Atoi(version); err != nil || n < 1 {
		return secrets.Secret{}, fmt.Errorf("get %s version %s: %w", name, version, secrets.ErrNotFound)
	}
	return s.read(ctx, name, version, opts)
}

// read fetches a secret's version, or its current one if version is empty,
// decoding its base64 if opts.Binary is set. KV reports an archived version
// as missing, so read checks the metadata to tell them apart.
func (s *Store) read(ctx context.Context, name, version string, opts secrets.ReadOptions) (secrets.Secret, error) {
	query := url.Values{}
	if version != "" {
		query.Set("version", version)
	}
	var resp response
	err := s.do(ctx, http.MethodGet, "data", name, query, nil, &resp)
	if errors.Is(err, secrets.ErrNotFound) {
		if m, mErr := s.metadata(ctx, name); mErr == nil && m.archived(version) {
			err = secrets.ErrArchived
		}
	}
	if err != nil {
		return secrets.Secret{}, fmt.Errorf("get %s: %w", name, err)
	}
	value, ok := resp.Data.Data[field]
	if !ok {
		return secrets.Secret{}, fmt.Errorf("get %s: secret has no %q field", name, field)
	}
	raw := []byte(value)
	if opts.Binary {
		if raw, err = base64.StdEncoding.DecodeString(value); err != nil {
			return secrets.Secret{}, fmt.Errorf("get %s: value isn't base64: %w", name, secrets.ErrInvalidValue)
		}
	}
	return secrets.Secret{Name: name, Value: raw, Version: strconv.Itoa(resp.Data.Metadata.Version)}, nil
}

// Create creates a secret. Binary values are stored as base64.
func (s *Store) Create(ctx context.Context, name string, value []byte, options ...secrets.WriteOption) (secrets.SecretInfo, error) {
	opts := secrets.NewWriteOptions(options...)
	if err := validPath(name); err != nil {
		return secrets.SecretInfo{}, fmt.Errorf("create: %w", err)
	}
	// Check-and-set version 0 writes only if the secret has no versions.
	info, err := s.write(ctx, name, value, opts, 0)
	if errors.Is(err, errCAS) {
		err = secrets.ErrAlreadyExists
		if m, mErr := s.metadata(ctx, name); mErr == nil && m.archived("") {
			err = secrets.ErrArchived
		}
	}
	if err != nil {
		return secrets.SecretInfo{}, fmt.Errorf("create %s: %w", name, err)
	}
	return info, nil
}

// Update writes an existing secret's new version. Binary values are stored
// as base64.
func (s *Store) Update(ctx context.Context, name string, value []byte, options ...secrets.WriteOption) (secrets.SecretInfo, error) {
	opts := secrets.NewWriteOptions(options...)
	if err := validPath(name); err != nil {
		return secrets.SecretInfo{}, fmt.Errorf("update: %w", err)
	}
	m, err := s.current(ctx, name)
	if err != nil {
		return secrets.SecretInfo{}, fmt.Errorf("update %s: %w", name, err)
	}
	// Check-and-set the version just read, so a secret destroyed and
	// created again in the meantime isn't overwritten.
	info, err := s.write(ctx, name, value, opts, m.Data.CurrentVersion)
	if errors.Is(err, errCAS) {
		err = errors.New("secret changed during update; retry")
	}
	if err != nil {
		return secrets.SecretInfo{}, fmt.Errorf("update %s: %w", name, err)
	}
	return info, nil
}

// errCAS means a write's check-and-set version didn't match.
var errCAS = errors.New("check-and-set version didn't match")

// write writes value as a secret's new version if its current version is
// cas, returning errCAS if it isn't.
func (s *Store) write(ctx context.Context, name string, value []byte, opts secrets.WriteOptions, cas int) (secrets.SecretInfo, error) {
	text := string(value)
	switch {
	case opts.Binary:
		text = base64.StdEncoding.EncodeToString(value)
	case !utf8.Valid(value):
		return secrets.SecretInfo{}, fmt.Errorf("text must be valid UTF-8: %w", secrets.ErrInvalidValue)
	}
	body := map[string]any{"data": map[string]string{field: text}, "options": map[string]int{"cas": cas}}
	var resp response
	err := s.do(ctx, http.MethodPost, "data", name, nil, body, &resp)
	var httpErr *httpError
	if errors.As(err, &httpErr) && httpErr.status == http.StatusBadRequest && strings.Contains(httpErr.message, "check-and-set") {
		return secrets.SecretInfo{}, errCAS
	}
	if err != nil {
		return secrets.SecretInfo{}, err
	}
	return secrets.SecretInfo{Name: name, Version: strconv.Itoa(resp.Data.Version)}, nil
}

// Archive soft-deletes a secret's current version.
func (s *Store) Archive(ctx context.Context, name string) error {
	if err := validPath(name); err != nil {
		return fmt.Errorf("archive: %w", err)
	}
	if _, err := s.existing(ctx, name); err != nil {
		return fmt.Errorf("archive %s: %w", name, err)
	}
	if err := s.do(ctx, http.MethodDelete, "data", name, nil, nil, nil); err != nil {
		return fmt.Errorf("archive %s: %w", name, err)
	}
	return nil
}

// Restore undeletes a secret's current version.
func (s *Store) Restore(ctx context.Context, name string) error {
	if err := validPath(name); err != nil {
		return fmt.Errorf("restore: %w", err)
	}
	m, err := s.existing(ctx, name)
	if err != nil {
		return fmt.Errorf("restore %s: %w", name, err)
	}
	if !m.archived("") {
		return nil
	}
	body := map[string]any{"versions": []int{m.Data.CurrentVersion}}
	if err := s.do(ctx, http.MethodPost, "undelete", name, nil, body, nil); err != nil {
		return fmt.Errorf("restore %s: %w", name, err)
	}
	return nil
}

// Destroy deletes a secret's metadata and all its versions.
func (s *Store) Destroy(ctx context.Context, name string) error {
	if err := validPath(name); err != nil {
		return fmt.Errorf("destroy: %w", err)
	}
	if _, err := s.metadata(ctx, name); err != nil {
		return fmt.Errorf("destroy %s: %w", name, err)
	}
	if err := s.do(ctx, http.MethodDelete, "metadata", name, nil, nil, nil); err != nil {
		return fmt.Errorf("destroy %s: %w", name, err)
	}
	return nil
}

// metadata reads a secret's metadata. It returns an error matching
// secrets.ErrNotFound if the secret doesn't exist.
func (s *Store) metadata(ctx context.Context, name string) (*metadata, error) {
	var m metadata
	if err := s.do(ctx, http.MethodGet, "metadata", name, nil, nil, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

// existing reads the metadata of a secret that has a version. It returns an
// error matching secrets.ErrNotFound if the secret has none.
func (s *Store) existing(ctx context.Context, name string) (*metadata, error) {
	m, err := s.metadata(ctx, name)
	if err != nil {
		return nil, err
	}
	if m.Data.CurrentVersion == 0 {
		return nil, secrets.ErrNotFound
	}
	return m, nil
}

// current reads the metadata of a secret whose current version is active.
// It returns an error matching secrets.ErrNotFound if the secret has no
// versions and secrets.ErrArchived if it's archived.
func (s *Store) current(ctx context.Context, name string) (*metadata, error) {
	m, err := s.existing(ctx, name)
	if err != nil {
		return nil, err
	}
	if m.archived("") {
		return nil, secrets.ErrArchived
	}
	return m, nil
}

// List returns the secrets whose names start with prefix. KV lists one
// directory at a time, so it lists prefix's directory and every
// subdirectory that matches, then reads each secret's metadata for its
// status.
func (s *Store) List(ctx context.Context, prefix string) ([]secrets.Entry, error) {
	dir, base := "", prefix
	if i := strings.LastIndex(prefix, "/"); i >= 0 {
		dir, base = prefix[:i+1], prefix[i+1:]
	}
	var names []string
	if err := s.list(ctx, dir, base, &names); err != nil {
		return nil, fmt.Errorf("list %s: %w", prefix, err)
	}
	slices.Sort(names)
	entries := make([]secrets.Entry, 0, len(names))
	for _, name := range names {
		status := secrets.StatusActive
		switch m, err := s.metadata(ctx, name); {
		case err != nil:
			status = secrets.StatusUnknown
		case m.archived(""):
			status = secrets.StatusArchived
		}
		entries = append(entries, secrets.Entry{Name: name, Status: status})
	}
	return entries, nil
}

// list appends to names every secret in dir, and in its subdirectories,
// whose name within dir starts with base. It skips keys that aren't valid
// secret names.
func (s *Store) list(ctx context.Context, dir, base string, names *[]string) error {
	var resp struct {
		Data struct {
			Keys []string `json:"keys"`
		} `json:"data"`
	}
	err := s.do(ctx, "LIST", "metadata", dir, nil, nil, &resp)
	if errors.Is(err, secrets.ErrNotFound) {
		return nil // An empty directory.
	}
	if err != nil {
		return err
	}
	for _, key := range resp.Data.Keys {
		switch {
		case !strings.HasPrefix(key, base):
		case strings.HasSuffix(key, "/"):
			if err := s.list(ctx, dir+key, "", names); err != nil {
				return err
			}
		default:
			*names = append(*names, dir+key)
		}
	}
	return nil
}

// httpError is an unsuccessful KV API response.
type httpError struct {
	status  int
	message string
}

// Error returns the HTTP status text and the server's message, if any.
func (e *httpError) Error() string {
	if e.message == "" {
		return http.StatusText(e.status)
	}
	return http.StatusText(e.status) + ": " + e.message
}

// do sends a request to the KV API at api ("data", "metadata" or "undelete") for name,
// and decodes a successful response into out. It returns an error matching
// secrets.ErrNotFound for 404 responses.
func (s *Store) do(ctx context.Context, method, api, name string, query url.Values, body, out any) error {
	var reqBody io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reqBody = bytes.NewReader(b)
	}
	u := s.address + "/v1/" + s.mount + "/" + api + "/" + escapePath(name)
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, reqBody)
	if err != nil {
		return err
	}
	req.Header.Set("X-Vault-Token", s.token)
	if s.namespace != "" {
		req.Header.Set("X-Vault-Namespace", s.namespace)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("reading response: %w", err)
	}

	switch {
	case resp.StatusCode == http.StatusNotFound:
		return secrets.ErrNotFound
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		var apiErr struct {
			Errors []string `json:"errors"`
		}
		_ = json.Unmarshal(data, &apiErr)
		return &httpError{status: resp.StatusCode, message: strings.Join(apiErr.Errors, "; ")}
	case out == nil || resp.StatusCode == http.StatusNoContent:
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("decoding response: %w", err)
	}
	return nil
}

// validPath returns an error matching secrets.ErrInvalidName unless name is
// a KV path: segments separated by "/", none of them empty, "." or "..".
func validPath(name string) error {
	for segment := range strings.SplitSeq(name, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return fmt.Errorf("%w: %q must be a path of segments separated by \"/\", none of them empty, \".\" or \"..\"", secrets.ErrInvalidName, name)
		}
	}
	return nil
}

// escapePath escapes each segment of a slash-separated secret name.
func escapePath(name string) string {
	segments := strings.Split(name, "/")
	for i, segment := range segments {
		segments[i] = url.PathEscape(segment)
	}
	return strings.Join(segments, "/")
}
