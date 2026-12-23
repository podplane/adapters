// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package googlesecretmanager

import (
	"context"
	"errors"
	"fmt"
	"hash/crc32"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	secretmanager "cloud.google.com/go/secretmanager/apiv1"
	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	"google.golang.org/api/iterator"
	"google.golang.org/api/option"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/podplane/adapters/secrets"
)

// castagnoli is the CRC32C table Secret Manager's checksums use.
var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// Config configures a Store. Credentials come from Application Default
// Credentials, such as GOOGLE_APPLICATION_CREDENTIALS or the metadata
// server, and are never read from configuration files.
type Config struct {
	// Project is the ID of the project that holds the secrets.
	Project string `json:"project"`
	// Location makes the Store use regional secrets in that location, such
	// as "us-central1", instead of global ones.
	Location string `json:"location"`
}

// Store is a secrets.Archiver backed by Secret Manager.
type Store struct {
	client *secretmanager.Client
	// parent is the resource name secrets are created under.
	parent string
	// regional means secrets are regional, so they have no replication
	// policy.
	regional bool
	// owned means Close closes client, which New created.
	owned bool
}

var _ secrets.Archiver = (*Store)(nil)

// PortableNames maps secret names to secret IDs with each "/" as "_", so
// a/b is a_b, as the Podplane operator names them. Secret names can't
// contain "_", so IDs map back unambiguously.
var PortableNames = secrets.NameMapping{Separator: "_"}

// New returns a Store for cfg, with a new client. A regional Store's client
// uses the location's regional endpoint. Close it when done.
func New(ctx context.Context, cfg Config) (*Store, error) {
	if cfg.Project == "" {
		return nil, errors.New("googlesecretmanager: project is required")
	}
	var opts []option.ClientOption
	if cfg.Location != "" {
		opts = append(opts, option.WithEndpoint("secretmanager."+cfg.Location+".rep.googleapis.com:443"))
	}
	client, err := secretmanager.NewClient(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("googlesecretmanager: creating client: %w", err)
	}
	s := NewFromClient(client, cfg)
	s.owned = true
	return s, nil
}

// NewFromClient returns a Store for the secrets cfg describes that uses
// client. For regional secrets, client must use the location's regional
// endpoint. Closing the Store doesn't close client.
func NewFromClient(client *secretmanager.Client, cfg Config) *Store {
	parent := "projects/" + cfg.Project
	if cfg.Location != "" {
		parent += "/locations/" + cfg.Location
	}
	return &Store{client: client, parent: parent, regional: cfg.Location != ""}
}

// Close closes the client if New created it.
func (s *Store) Close() error {
	if !s.owned {
		return nil
	}
	return s.client.Close()
}

// Get returns a secret's latest version. Values are returned as stored, so
// ReadOptions has no effect.
func (s *Store) Get(ctx context.Context, name string, _ ...secrets.ReadOption) (secrets.Secret, error) {
	if err := validID(name); err != nil {
		return secrets.Secret{}, fmt.Errorf("get: %w", err)
	}
	secret, err := s.access(ctx, name, "latest")
	if err != nil {
		return secrets.Secret{}, fmt.Errorf("get %s: %w", name, err)
	}
	return secret, nil
}

// GetVersion returns one version of a secret. Values are returned as
// stored, so read options have no effect.
func (s *Store) GetVersion(ctx context.Context, name, version string, _ ...secrets.ReadOption) (secrets.Secret, error) {
	if err := validID(name); err != nil {
		return secrets.Secret{}, fmt.Errorf("get: %w", err)
	}
	if n, err := strconv.ParseUint(version, 10, 63); err != nil || n == 0 {
		// Secret Manager would read "latest" or an alias, or reject the
		// name as invalid.
		return secrets.Secret{}, fmt.Errorf("get %s version %s: %w", name, version, secrets.ErrNotFound)
	}
	secret, err := s.access(ctx, name, version)
	if err != nil {
		return secrets.Secret{}, fmt.Errorf("get %s version %s: %w", name, version, err)
	}
	return secret, nil
}

// access reads one version of a secret and verifies its checksum. Secret
// Manager refuses to read a version that isn't enabled, so access looks up
// its state to report a disabled version as archived and a destroyed one as
// missing.
func (s *Store) access(ctx context.Context, name, version string) (secrets.Secret, error) {
	versionName := s.secretName(name) + "/versions/" + version
	resp, err := s.client.AccessSecretVersion(ctx, &secretmanagerpb.AccessSecretVersionRequest{Name: versionName})
	if status.Code(err) == codes.FailedPrecondition {
		v, vErr := s.client.GetSecretVersion(ctx, &secretmanagerpb.GetSecretVersionRequest{Name: versionName})
		switch {
		case vErr != nil:
		case v.GetState() == secretmanagerpb.SecretVersion_DISABLED:
			return secrets.Secret{}, fmt.Errorf("%w: %w", secrets.ErrArchived, err)
		case v.GetState() == secretmanagerpb.SecretVersion_DESTROYED:
			return secrets.Secret{}, fmt.Errorf("%w: %w", secrets.ErrNotFound, err)
		}
	}
	if err != nil {
		return secrets.Secret{}, mapError(err)
	}
	data := resp.GetPayload().GetData()
	if sum := resp.GetPayload().DataCrc32C; sum != nil && int64(crc32.Checksum(data, castagnoli)) != *sum {
		return secrets.Secret{}, errors.New("payload doesn't match its checksum")
	}
	return secrets.Secret{Name: name, Value: data, Version: path.Base(resp.GetName())}, nil
}

// Create creates a secret and adds its first version. Values can be any
// bytes, so binary values are stored as given.
func (s *Store) Create(ctx context.Context, name string, value []byte, options ...secrets.WriteOption) (secrets.SecretInfo, error) {
	opts := secrets.NewWriteOptions(options...)
	if err := validID(name); err != nil {
		return secrets.SecretInfo{}, fmt.Errorf("create: %w", err)
	}
	if !opts.Binary && !utf8.Valid(value) {
		return secrets.SecretInfo{}, fmt.Errorf("create %s: text must be valid UTF-8: %w", name, secrets.ErrInvalidValue)
	}
	secret := &secretmanagerpb.Secret{}
	if !s.regional {
		secret.Replication = &secretmanagerpb.Replication{
			Replication: &secretmanagerpb.Replication_Automatic_{Automatic: &secretmanagerpb.Replication_Automatic{}},
		}
	}
	created, err := s.client.CreateSecret(ctx, &secretmanagerpb.CreateSecretRequest{
		Parent:   s.parent,
		SecretId: name,
		Secret:   secret,
	})
	if status.Code(err) == codes.AlreadyExists {
		return secrets.SecretInfo{}, fmt.Errorf("create %s: %w", name, s.existsError(ctx, name))
	}
	if err != nil {
		return secrets.SecretInfo{}, fmt.Errorf("create %s: %w", name, mapError(err))
	}
	// Only the creator adds the first version: an existing secret with no
	// versions may belong to a creator still adding one.
	info, err := s.addVersion(ctx, name, value)
	if err == nil {
		return info, nil
	}
	err = fmt.Errorf("create %s: %w", name, mapError(err))
	// Remove the secret again, or Create would find it existing while Get
	// finds it missing.
	if rbErr := s.rollback(ctx, created); rbErr != nil {
		err = fmt.Errorf("%w; also couldn't delete the empty secret it created: %w", err, rbErr)
	}
	return secrets.SecretInfo{}, err
}

// existsError returns the error for creating a secret that exists, which
// depends on its latest version's state, as in the Podplane operator.
func (s *Store) existsError(ctx context.Context, name string) error {
	state, err := s.latestState(ctx, name)
	switch {
	case err != nil:
		return err
	case state == secretmanagerpb.SecretVersion_STATE_UNSPECIFIED:
		return fmt.Errorf("%w: it's awaiting initialization; wait for its creator or stop its writers before administrative recovery", secrets.ErrAlreadyExists)
	case state == secretmanagerpb.SecretVersion_DISABLED:
		return secrets.ErrArchived
	case state == secretmanagerpb.SecretVersion_DESTROYED:
		return fmt.Errorf("%w: it retains destroyed history; explicitly destroy the secret before recreating it", secrets.ErrAlreadyExists)
	}
	return secrets.ErrAlreadyExists
}

// Update adds a version to a secret whose latest version is enabled.
func (s *Store) Update(ctx context.Context, name string, value []byte, options ...secrets.WriteOption) (secrets.SecretInfo, error) {
	opts := secrets.NewWriteOptions(options...)
	if err := validID(name); err != nil {
		return secrets.SecretInfo{}, fmt.Errorf("update: %w", err)
	}
	if !opts.Binary && !utf8.Valid(value) {
		return secrets.SecretInfo{}, fmt.Errorf("update %s: text must be valid UTF-8: %w", name, secrets.ErrInvalidValue)
	}
	state, err := s.latestState(ctx, name)
	switch {
	case err != nil:
	case state == secretmanagerpb.SecretVersion_DISABLED:
		err = secrets.ErrArchived
	case state != secretmanagerpb.SecretVersion_ENABLED:
		err = secrets.ErrNotFound
	}
	if err != nil {
		return secrets.SecretInfo{}, fmt.Errorf("update %s: %w", name, err)
	}
	info, err := s.addVersion(ctx, name, value)
	if err != nil {
		return secrets.SecretInfo{}, fmt.Errorf("update %s: %w", name, mapError(err))
	}
	return info, nil
}

// rollbackTimeout bounds rollback, which runs even if Create's context is
// done, so Create returns soon after its caller gives up. Rollback's two
// requests normally take well under a second.
const rollbackTimeout = 2 * time.Second

// rollback deletes a secret that Create made but couldn't add a version to,
// unless another writer has added one since. The etag stops it deleting a
// secret someone else deleted and created again in the meantime.
func (s *Store) rollback(ctx context.Context, secret *secretmanagerpb.Secret) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
	defer cancel()
	it := s.client.ListSecretVersions(ctx, &secretmanagerpb.ListSecretVersionsRequest{Parent: secret.GetName(), PageSize: 1})
	switch _, err := it.Next(); {
	case err == nil:
		return nil // Another writer added a version, so the secret is theirs.
	case !errors.Is(err, iterator.Done):
		return err
	}
	err := s.client.DeleteSecret(ctx, &secretmanagerpb.DeleteSecretRequest{Name: secret.GetName(), Etag: secret.GetEtag()})
	if err != nil && status.Code(err) != codes.NotFound {
		return err
	}
	return nil
}

// addVersion adds a version to an existing secret, returning the gRPC
// error unmapped.
func (s *Store) addVersion(ctx context.Context, name string, value []byte) (secrets.SecretInfo, error) {
	sum := int64(crc32.Checksum(value, castagnoli))
	v, err := s.client.AddSecretVersion(ctx, &secretmanagerpb.AddSecretVersionRequest{
		Parent:  s.secretName(name),
		Payload: &secretmanagerpb.SecretPayload{Data: value, DataCrc32C: &sum},
	})
	if err != nil {
		return secrets.SecretInfo{}, err
	}
	return secrets.SecretInfo{Name: name, Version: path.Base(v.GetName())}, nil
}

// Archive disables every enabled version of a secret, so a later Destroy
// can remove them.
func (s *Store) Archive(ctx context.Context, name string) error {
	if err := validID(name); err != nil {
		return fmt.Errorf("archive: %w", err)
	}
	versions, err := s.versions(ctx, name)
	if err != nil {
		return fmt.Errorf("archive %s: %w", name, err)
	}
	found := false
	for _, v := range versions {
		switch v.GetState() {
		case secretmanagerpb.SecretVersion_ENABLED:
			if _, err := s.client.DisableSecretVersion(ctx, &secretmanagerpb.DisableSecretVersionRequest{Name: v.GetName()}); err != nil {
				return fmt.Errorf("archive %s: %w", name, mapError(err))
			}
			found = true
		case secretmanagerpb.SecretVersion_DISABLED:
			found = true
		}
	}
	if !found {
		return fmt.Errorf("archive %s: %w", name, secrets.ErrNotFound)
	}
	return nil
}

// Restore enables a secret's latest version. Older versions stay disabled.
func (s *Store) Restore(ctx context.Context, name string) error {
	if err := validID(name); err != nil {
		return fmt.Errorf("restore: %w", err)
	}
	latest, err := s.client.GetSecretVersion(ctx, &secretmanagerpb.GetSecretVersionRequest{Name: s.secretName(name) + "/versions/latest"})
	if err != nil {
		return fmt.Errorf("restore %s: %w", name, mapError(err))
	}
	if latest.GetState() == secretmanagerpb.SecretVersion_ENABLED {
		return nil
	}
	if _, err := s.client.EnableSecretVersion(ctx, &secretmanagerpb.EnableSecretVersionRequest{Name: latest.GetName()}); err != nil {
		return fmt.Errorf("restore %s: %w", name, mapError(err))
	}
	return nil
}

// Destroy destroys an archived secret's versions, then deletes the secret,
// as the Podplane operator does. It returns secrets.ErrActive, and changes
// nothing, if any version is enabled. Etags stop it destroying a secret
// that's changed since it looked, but not versions added meanwhile, so stop
// other writers first.
func (s *Store) Destroy(ctx context.Context, name string) error {
	if err := validID(name); err != nil {
		return fmt.Errorf("destroy: %w", err)
	}
	if err := s.destroy(ctx, name); err != nil {
		return fmt.Errorf("destroy %s: %w", name, err)
	}
	return nil
}

// destroy implements Destroy for a valid name.
func (s *Store) destroy(ctx context.Context, name string) error {
	secret, err := s.client.GetSecret(ctx, &secretmanagerpb.GetSecretRequest{Name: s.secretName(name)})
	if err != nil {
		return mapError(err)
	}
	if secret.GetEtag() == "" {
		return errors.New("can't safely destroy a secret without its etag")
	}
	versions, err := s.versions(ctx, name)
	if err != nil {
		return err
	}
	if len(versions) == 0 {
		return errors.New("it has no versions and may still be initializing; stop its writers before administrative recovery")
	}
	// Check every version before destroying any, so an active secret is
	// left unchanged.
	for _, v := range versions {
		switch v.GetState() {
		case secretmanagerpb.SecretVersion_ENABLED:
			return secrets.ErrActive
		case secretmanagerpb.SecretVersion_DISABLED:
			if v.GetEtag() == "" {
				return errors.New("can't safely destroy a version without its etag")
			}
		case secretmanagerpb.SecretVersion_DESTROYED:
		default:
			return fmt.Errorf("can't destroy a version in state %s", v.GetState())
		}
	}
	// The versions must belong to the secret whose etag we have, or we could
	// destroy a replacement's versions before its delete fails.
	current, err := s.client.GetSecret(ctx, &secretmanagerpb.GetSecretRequest{Name: s.secretName(name)})
	if err != nil {
		return mapError(err)
	}
	if current.GetEtag() != secret.GetEtag() {
		return errors.New("it changed during destroy; inspect its current state before retrying")
	}
	for _, v := range versions {
		if v.GetState() != secretmanagerpb.SecretVersion_DISABLED {
			continue
		}
		destroyed, err := s.client.DestroySecretVersion(ctx, &secretmanagerpb.DestroySecretVersionRequest{Name: v.GetName(), Etag: v.GetEtag()})
		if err != nil {
			return mapError(err)
		}
		if destroyed.GetState() != secretmanagerpb.SecretVersion_DESTROYED {
			return errors.New("it has a version pending destruction; wait for it to be destroyed before retrying")
		}
	}
	return mapError(s.client.DeleteSecret(ctx, &secretmanagerpb.DeleteSecretRequest{Name: s.secretName(name), Etag: secret.GetEtag()}))
}

// versions returns every version of a secret, reading them all before the
// caller changes any.
func (s *Store) versions(ctx context.Context, name string) ([]*secretmanagerpb.SecretVersion, error) {
	var versions []*secretmanagerpb.SecretVersion
	it := s.client.ListSecretVersions(ctx, &secretmanagerpb.ListSecretVersionsRequest{Parent: s.secretName(name)})
	for {
		v, err := it.Next()
		if errors.Is(err, iterator.Done) {
			return versions, nil
		}
		if err != nil {
			return nil, mapError(err)
		}
		versions = append(versions, v)
	}
}

// latestState returns the state of a secret's latest version, or
// STATE_UNSPECIFIED if it has none or doesn't exist.
func (s *Store) latestState(ctx context.Context, name string) (secretmanagerpb.SecretVersion_State, error) {
	v, err := s.client.GetSecretVersion(ctx, &secretmanagerpb.GetSecretVersionRequest{Name: s.secretName(name) + "/versions/latest"})
	switch {
	case status.Code(err) == codes.NotFound:
		return secretmanagerpb.SecretVersion_STATE_UNSPECIFIED, nil
	case err != nil:
		return secretmanagerpb.SecretVersion_STATE_UNSPECIFIED, err
	}
	return v.GetState(), nil
}

// List returns the secrets whose names start with prefix, reading every
// secret in the project or location, since Secret Manager can't filter by
// prefix. A secret is archived if its latest version is disabled. It skips
// secrets with no versions, or whose latest is destroyed, as the Podplane
// operator does.
func (s *Store) List(ctx context.Context, prefix string) ([]secrets.Entry, error) {
	var entries []secrets.Entry
	it := s.client.ListSecrets(ctx, &secretmanagerpb.ListSecretsRequest{Parent: s.parent})
	for {
		secret, err := it.Next()
		if errors.Is(err, iterator.Done) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("list %s: %w", prefix, err)
		}
		name := path.Base(secret.GetName())
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		entry := secrets.Entry{Name: name, Status: secrets.StatusActive}
		switch state, err := s.latestState(ctx, name); {
		case err != nil:
			entry.Status = secrets.StatusUnknown
		case state == secretmanagerpb.SecretVersion_STATE_UNSPECIFIED, state == secretmanagerpb.SecretVersion_DESTROYED:
			continue
		case state == secretmanagerpb.SecretVersion_DISABLED:
			entry.Status = secrets.StatusArchived
		}
		entries = append(entries, entry)
	}
	slices.SortFunc(entries, func(a, b secrets.Entry) int { return strings.Compare(a.Name, b.Name) })
	return entries, nil
}

// secretName returns a secret's resource name.
func (s *Store) secretName(id string) string {
	return s.parent + "/secrets/" + id
}

// validID returns an error matching secrets.ErrInvalidName unless id is a
// secret ID: 1 to 255 letters, digits, "_" and "-".
func validID(id string) error {
	ok := id != "" && len(id) <= 255
	for _, c := range []byte(id) {
		ok = ok && ('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '_' || c == '-')
	}
	if !ok {
		return fmt.Errorf("%w: %q must be 1 to 255 letters, digits, \"_\" and \"-\"", secrets.ErrInvalidName, id)
	}
	return nil
}

// mapError wraps err with the secrets error it means, if any. It returns
// nil for a nil err.
func mapError(err error) error {
	switch status.Code(err) {
	case codes.OK:
		return nil
	case codes.NotFound:
		return fmt.Errorf("%w: %w", secrets.ErrNotFound, err)
	case codes.AlreadyExists:
		return fmt.Errorf("%w: %w", secrets.ErrAlreadyExists, err)
	}
	return err
}
