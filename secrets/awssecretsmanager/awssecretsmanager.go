// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package awssecretsmanager

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager/types"

	"github.com/podplane/adapters/secrets"
)

// Config configures a Store. Credentials come from the AWS SDK's default
// chain, such as environment variables, shared config files and instance
// roles, and are never read from configuration files.
type Config struct {
	// Region is the region to use. It defaults to the SDK's, such as from
	// AWS_REGION.
	Region string `json:"region"`
	// Endpoint overrides the Secrets Manager endpoint, such as for an
	// emulator.
	Endpoint string `json:"endpoint"`
	// Profile is the shared config profile to use, if not the default.
	Profile string `json:"profile"`
	// RecoveryWindowDays is how long, from 7 to 30 days, an archived
	// secret can be restored before Secrets Manager deletes it. It
	// defaults to 30, as in the Podplane operator.
	RecoveryWindowDays int `json:"recovery_window_days"`
}

// Store is a secrets.Archiver backed by AWS Secrets Manager.
type Store struct {
	client         *secretsmanager.Client
	recoveryWindow int64
}

var _ secrets.Archiver = (*Store)(nil)

// New returns a Store for cfg, with a client configured from it.
func New(ctx context.Context, cfg Config) (*Store, error) {
	if cfg.RecoveryWindowDays != 0 && (cfg.RecoveryWindowDays < 7 || cfg.RecoveryWindowDays > 30) {
		return nil, fmt.Errorf("awssecretsmanager: recovery window must be 7 to 30 days, not %d", cfg.RecoveryWindowDays)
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
		return nil, fmt.Errorf("awssecretsmanager: loading AWS config: %w", err)
	}
	client := secretsmanager.NewFromConfig(awsCfg, func(o *secretsmanager.Options) {
		if cfg.Endpoint != "" {
			o.BaseEndpoint = aws.String(cfg.Endpoint)
		}
	})
	s := NewFromClient(client)
	if cfg.RecoveryWindowDays != 0 {
		s.recoveryWindow = int64(cfg.RecoveryWindowDays)
	}
	return s, nil
}

// defaultRecoveryWindow is how many days an archived secret can be
// restored, unless Config says otherwise.
const defaultRecoveryWindow = 30

// NewFromClient returns a Store that uses client, with the default
// recovery window.
func NewFromClient(client *secretsmanager.Client) *Store {
	return &Store{client: client, recoveryWindow: defaultRecoveryWindow}
}

// Get returns a secret's current version.
func (s *Store) Get(ctx context.Context, name string) (secrets.Secret, error) {
	if err := secrets.ValidateName(name); err != nil {
		return secrets.Secret{}, fmt.Errorf("get: %w", err)
	}
	out, err := s.client.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: aws.String(secretName(name))})
	if err != nil {
		return secrets.Secret{}, fmt.Errorf("get %s: %w", name, mapError(err))
	}
	return secret(name, out), nil
}

// GetVersion returns one version of a secret.
func (s *Store) GetVersion(ctx context.Context, name, version string) (secrets.Secret, error) {
	if err := secrets.ValidateName(name); err != nil {
		return secrets.Secret{}, fmt.Errorf("get: %w", err)
	}
	if len(version) < 32 || len(version) > 64 {
		// Secrets Manager rejects these as invalid rather than missing.
		return secrets.Secret{}, fmt.Errorf("get %s version %s: %w", name, version, secrets.ErrNotFound)
	}
	out, err := s.client.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: aws.String(secretName(name)), VersionId: &version})
	if err != nil {
		return secrets.Secret{}, fmt.Errorf("get %s version %s: %w", name, version, mapError(err))
	}
	return secret(name, out), nil
}

// Create creates a secret.
func (s *Store) Create(ctx context.Context, name string, value []byte, opts secrets.WriteOptions) (secrets.SecretInfo, error) {
	if err := secrets.ValidateName(name); err != nil {
		return secrets.SecretInfo{}, fmt.Errorf("create: %w", err)
	}
	text, binary, err := payload(value, opts)
	if err != nil {
		return secrets.SecretInfo{}, fmt.Errorf("create %s: %w", name, err)
	}
	out, err := s.client.CreateSecret(ctx, &secretsmanager.CreateSecretInput{
		Name:         aws.String(secretName(name)),
		SecretString: text,
		SecretBinary: binary,
	})
	if err != nil {
		return secrets.SecretInfo{}, fmt.Errorf("create %s: %w", name, mapError(err))
	}
	return secrets.SecretInfo{Name: name, Version: aws.ToString(out.VersionId)}, nil
}

// Update writes an existing secret's new version.
func (s *Store) Update(ctx context.Context, name string, value []byte, opts secrets.WriteOptions) (secrets.SecretInfo, error) {
	if err := secrets.ValidateName(name); err != nil {
		return secrets.SecretInfo{}, fmt.Errorf("update: %w", err)
	}
	text, binary, err := payload(value, opts)
	if err != nil {
		return secrets.SecretInfo{}, fmt.Errorf("update %s: %w", name, err)
	}
	out, err := s.client.PutSecretValue(ctx, &secretsmanager.PutSecretValueInput{
		SecretId:     aws.String(secretName(name)),
		SecretString: text,
		SecretBinary: binary,
	})
	if err != nil {
		return secrets.SecretInfo{}, fmt.Errorf("update %s: %w", name, mapError(err))
	}
	return secrets.SecretInfo{Name: name, Version: aws.ToString(out.VersionId)}, nil
}

// payload returns a write's SecretString for text, which must be valid
// UTF-8, or its SecretBinary for binary values.
func payload(value []byte, opts secrets.WriteOptions) (text *string, binary []byte, err error) {
	switch {
	case opts.Binary:
		return nil, value, nil
	case !utf8.Valid(value):
		return nil, nil, fmt.Errorf("text must be valid UTF-8: %w", secrets.ErrInvalidValue)
	}
	return aws.String(string(value)), nil, nil
}

// Archive schedules a secret for deletion after the Store's recovery
// window.
func (s *Store) Archive(ctx context.Context, name string) error {
	if err := secrets.ValidateName(name); err != nil {
		return fmt.Errorf("archive: %w", err)
	}
	_, err := s.client.DeleteSecret(ctx, &secretsmanager.DeleteSecretInput{
		SecretId:             aws.String(secretName(name)),
		RecoveryWindowInDays: aws.Int64(s.recoveryWindow),
	})
	if err := mapError(err); err != nil && !errors.Is(err, secrets.ErrArchived) {
		return fmt.Errorf("archive %s: %w", name, err)
	}
	return nil
}

// Restore cancels a secret's scheduled deletion. Secrets Manager refuses to
// restore a secret that isn't scheduled for deletion, so Restore checks
// first.
func (s *Store) Restore(ctx context.Context, name string) error {
	if err := secrets.ValidateName(name); err != nil {
		return fmt.Errorf("restore: %w", err)
	}
	id := aws.String(secretName(name))
	secret, err := s.client.DescribeSecret(ctx, &secretsmanager.DescribeSecretInput{SecretId: id})
	if err != nil {
		return fmt.Errorf("restore %s: %w", name, mapError(err))
	}
	if secret.DeletedDate == nil {
		return nil
	}
	if _, err := s.client.RestoreSecret(ctx, &secretsmanager.RestoreSecretInput{SecretId: id}); err != nil {
		return fmt.Errorf("restore %s: %w", name, mapError(err))
	}
	return nil
}

// Destroy deletes a secret immediately, without a recovery window, whether
// or not it's archived.
func (s *Store) Destroy(ctx context.Context, name string) error {
	if err := secrets.ValidateName(name); err != nil {
		return fmt.Errorf("destroy: %w", err)
	}
	_, err := s.client.DeleteSecret(ctx, &secretsmanager.DeleteSecretInput{
		SecretId:                   aws.String(secretName(name)),
		ForceDeleteWithoutRecovery: aws.Bool(true),
	})
	if err != nil {
		return fmt.Errorf("destroy %s: %w", name, mapError(err))
	}
	return nil
}

// List returns the secrets whose names start with prefix, including those
// scheduled for deletion, which are archived.
func (s *Store) List(ctx context.Context, prefix string) ([]secrets.Entry, error) {
	// The name filter matches prefixes case-insensitively, so check each
	// name below too.
	input := &secretsmanager.ListSecretsInput{
		IncludePlannedDeletion: aws.Bool(true),
		Filters:                []types.Filter{{Key: types.FilterNameStringTypeName, Values: []string{secretName(prefix)}}},
	}
	var entries []secrets.Entry
	for pages := secretsmanager.NewListSecretsPaginator(s.client, input); pages.HasMorePages(); {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("list %s: %w", prefix, err)
		}
		for _, secret := range page.SecretList {
			name, ok := nameOf(aws.ToString(secret.Name))
			if !ok || !strings.HasPrefix(name, prefix) {
				continue
			}
			entry := secrets.Entry{Name: name, Status: secrets.StatusActive}
			if secret.DeletedDate != nil {
				// The Podplane operator reports DeletedDate as the
				// restore deadline too.
				entry.Status, entry.RestoreUntil = secrets.StatusArchived, *secret.DeletedDate
			}
			entries = append(entries, entry)
		}
	}
	slices.SortFunc(entries, func(a, b secrets.Entry) int { return strings.Compare(a.Name, b.Name) })
	return entries, nil
}

// secretName returns the Secrets Manager name for a secret, the path with a
// leading slash, as the Podplane operator names them.
func secretName(name string) string {
	return "/" + name
}

// nameOf returns the secret name for a Secrets Manager name, if it has one.
func nameOf(id string) (string, bool) {
	name, ok := strings.CutPrefix(id, "/")
	return name, ok && secrets.ValidateName(name) == nil
}

// secret converts a GetSecretValue response, which holds text or bytes.
func secret(name string, out *secretsmanager.GetSecretValueOutput) secrets.Secret {
	value := out.SecretBinary
	if out.SecretString != nil {
		value = []byte(*out.SecretString)
	}
	return secrets.Secret{Name: name, Value: value, Version: aws.ToString(out.VersionId)}
}

// mapError wraps err with the secrets error it means, if any. It returns
// nil for a nil err.
func mapError(err error) error {
	var (
		notFound *types.ResourceNotFoundException
		exists   *types.ResourceExistsException
		invalid  *types.InvalidRequestException
	)
	switch {
	case err == nil:
		return nil
	case errors.As(err, &notFound):
		return fmt.Errorf("%w: %w", secrets.ErrNotFound, err)
	case errors.As(err, &exists):
		return fmt.Errorf("%w: %w", secrets.ErrAlreadyExists, err)
	case errors.As(err, &invalid) && strings.Contains(strings.ToLower(invalid.ErrorMessage()), "deletion"):
		// Secrets Manager refuses most requests for a secret scheduled
		// for deletion, which the Podplane operator treats as archived.
		return fmt.Errorf("%w: %w", secrets.ErrArchived, err)
	}
	return err
}
