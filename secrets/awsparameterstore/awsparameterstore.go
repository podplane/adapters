// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package awsparameterstore

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/aws/aws-sdk-go-v2/service/ssm/types"

	"github.com/podplane/adapters/secrets"
)

// Config configures a Store. Credentials come from the AWS SDK's default
// chain, such as environment variables, shared config files and instance
// roles, and are never read from configuration files.
type Config struct {
	// Region is the region to use. It defaults to the SDK's, such as from
	// AWS_REGION.
	Region string `json:"region"`
	// Endpoint overrides the Systems Manager endpoint, such as for an
	// emulator.
	Endpoint string `json:"endpoint"`
	// Profile is the shared config profile to use, if not the default.
	Profile string `json:"profile"`
	// KMSKeyID is the KMS key that encrypts new values, if not the
	// account's default key for Parameter Store.
	KMSKeyID string `json:"kms_key_id"`
}

// Store is a secrets.Store backed by Parameter Store.
type Store struct {
	client   *ssm.Client
	kmsKeyID string
}

var _ secrets.Store = (*Store)(nil)

// PortableNames maps secret names to parameter names with a leading slash,
// so a/b is /a/b, as the Podplane operator names them.
var PortableNames = secrets.NameMapping{Lead: "/", Separator: "/"}

// New returns a Store for cfg, with a client configured from it.
func New(ctx context.Context, cfg Config) (*Store, error) {
	var opts []func(*config.LoadOptions) error
	if cfg.Region != "" {
		opts = append(opts, config.WithRegion(cfg.Region))
	}
	if cfg.Profile != "" {
		opts = append(opts, config.WithSharedConfigProfile(cfg.Profile))
	}
	awsCfg, err := config.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("awsparameterstore: loading AWS config: %w", err)
	}
	client := ssm.NewFromConfig(awsCfg, func(o *ssm.Options) {
		if cfg.Endpoint != "" {
			o.BaseEndpoint = aws.String(cfg.Endpoint)
		}
	})
	s := NewFromClient(client)
	s.kmsKeyID = cfg.KMSKeyID
	return s, nil
}

// NewFromClient returns a Store that uses client and encrypts values with
// the account's default key.
func NewFromClient(client *ssm.Client) *Store {
	return &Store{client: client}
}

// Get returns a secret's current version. Read with secrets.Binary, it
// decodes a binary value's base64.
func (s *Store) Get(ctx context.Context, name string, options ...secrets.ReadOption) (secrets.Secret, error) {
	opts := secrets.NewReadOptions(options...)
	secret, err := s.get(ctx, name, "", opts)
	if err != nil {
		return secrets.Secret{}, fmt.Errorf("get %s: %w", name, err)
	}
	return secret, nil
}

// GetVersion accepts a version number or label and returns the resolved
// version number. Read with secrets.Binary, it decodes a binary value's base64.
func (s *Store) GetVersion(ctx context.Context, name, version string, options ...secrets.ReadOption) (secrets.Secret, error) {
	opts := secrets.NewReadOptions(options...)
	if !validVersion(version) {
		return secrets.Secret{}, fmt.Errorf("get %s version %s: %w", name, version, secrets.ErrNotFound)
	}
	secret, err := s.get(ctx, name, version, opts)
	if err != nil {
		return secrets.Secret{}, fmt.Errorf("get %s version %s: %w", name, version, err)
	}
	return secret, nil
}

// get reads a secret's parameter, at version if it isn't empty, decoding
// its base64 if opts.Binary is set.
func (s *Store) get(ctx context.Context, name, version string, opts secrets.ReadOptions) (secrets.Secret, error) {
	region, err := readRegion(name)
	if err != nil {
		return secrets.Secret{}, err
	}
	selector := name
	if version != "" {
		selector += ":" + version
	}
	out, err := s.client.GetParameter(ctx, &ssm.GetParameterInput{Name: &selector, WithDecryption: aws.Bool(true)}, func(o *ssm.Options) {
		if region != "" {
			o.Region = region
		}
	})
	if err != nil {
		return secrets.Secret{}, mapError(err)
	}
	p := out.Parameter
	value := []byte(aws.ToString(p.Value))
	if opts.Binary {
		if value, err = base64.StdEncoding.DecodeString(aws.ToString(p.Value)); err != nil {
			return secrets.Secret{}, fmt.Errorf("value isn't base64: %w", secrets.ErrInvalidValue)
		}
	}
	return secrets.Secret{
		Name:    name,
		Value:   value,
		Version: strconv.FormatInt(p.Version, 10),
	}, nil
}

// Create creates a secret. It returns secrets.ErrInvalidValue for an empty
// value, which Parameter Store can't hold.
func (s *Store) Create(ctx context.Context, name string, value []byte, options ...secrets.WriteOption) (secrets.SecretInfo, error) {
	opts := secrets.NewWriteOptions(options...)
	if err := validName(name); err != nil {
		return secrets.SecretInfo{}, fmt.Errorf("create: %w", err)
	}
	info, err := s.put(ctx, name, value, opts, false)
	if err != nil {
		return secrets.SecretInfo{}, fmt.Errorf("create %s: %w", name, err)
	}
	return info, nil
}

// Update writes an existing secret's new version. Parameter Store can't
// overwrite only an existing parameter, so Update checks it exists first,
// as the Podplane operator does. A secret destroyed between the two
// requests is created again. It returns secrets.ErrInvalidValue for an
// empty value, which Parameter Store can't hold.
func (s *Store) Update(ctx context.Context, name string, value []byte, options ...secrets.WriteOption) (secrets.SecretInfo, error) {
	opts := secrets.NewWriteOptions(options...)
	if err := validName(name); err != nil {
		return secrets.SecretInfo{}, fmt.Errorf("update: %w", err)
	}
	if _, err := s.client.GetParameter(ctx, &ssm.GetParameterInput{Name: aws.String(name)}); err != nil {
		return secrets.SecretInfo{}, fmt.Errorf("update %s: %w", name, mapError(err))
	}
	info, err := s.put(ctx, name, value, opts, true)
	if err != nil {
		return secrets.SecretInfo{}, fmt.Errorf("update %s: %w", name, err)
	}
	return info, nil
}

// put writes value as a secret's parameter, as base64 if it's binary.
func (s *Store) put(ctx context.Context, name string, value []byte, opts secrets.WriteOptions, overwrite bool) (secrets.SecretInfo, error) {
	text := string(value)
	switch {
	case opts.Binary:
		text = base64.StdEncoding.EncodeToString(value)
	case !utf8.Valid(value):
		return secrets.SecretInfo{}, fmt.Errorf("text must be valid UTF-8: %w", secrets.ErrInvalidValue)
	}
	if text == "" {
		return secrets.SecretInfo{}, fmt.Errorf("parameter values can't be empty: %w", secrets.ErrInvalidValue)
	}
	out, err := s.client.PutParameter(ctx, &ssm.PutParameterInput{
		Name:      aws.String(name),
		Value:     aws.String(text),
		Type:      types.ParameterTypeSecureString,
		KeyId:     optional(s.kmsKeyID),
		Overwrite: aws.Bool(overwrite),
	})
	if err != nil {
		return secrets.SecretInfo{}, mapError(err)
	}
	return secrets.SecretInfo{Name: name, Version: strconv.FormatInt(out.Version, 10)}, nil
}

// Destroy deletes a secret and all its versions.
func (s *Store) Destroy(ctx context.Context, name string) error {
	if err := validName(name); err != nil {
		return fmt.Errorf("destroy: %w", err)
	}
	if _, err := s.client.DeleteParameter(ctx, &ssm.DeleteParameterInput{Name: aws.String(name)}); err != nil {
		return fmt.Errorf("destroy %s: %w", name, mapError(err))
	}
	return nil
}

// List returns active parameters. An ARN prefix selects a region and owner,
// including parameters shared with the caller through AWS RAM.
func (s *Store) List(ctx context.Context, prefix string) ([]secrets.Entry, error) {
	input := &ssm.DescribeParametersInput{}
	var options []func(*ssm.Options)
	qualified := strings.HasPrefix(prefix, "arn:")
	if qualified {
		m := parameterARN.FindStringSubmatch(prefix)
		if m == nil || len(prefix) > 1011 || strings.Contains(m[3], "//") {
			return nil, fmt.Errorf("list: %w: invalid parameter ARN prefix %q", secrets.ErrInvalidName, prefix)
		}
		// Both flat names and rooted paths start with parameter/ in ARNs,
		// so a single Name filter can't match both.
		options = append(options, func(o *ssm.Options) { o.Region = m[2] })
	} else if prefix != "" {
		input.ParameterFilters = []types.ParameterStringFilter{{
			Key:    aws.String("Name"),
			Option: aws.String("BeginsWith"),
			Values: []string{prefix},
		}}
	}
	var entries []secrets.Entry
	for {
		for pages := ssm.NewDescribeParametersPaginator(s.client, input); pages.HasMorePages(); {
			page, err := pages.NextPage(ctx, options...)
			if err != nil {
				return nil, fmt.Errorf("list %s: %w", prefix, err)
			}
			for _, p := range page.Parameters {
				name := aws.ToString(p.Name)
				if qualified {
					name = aws.ToString(p.ARN)
				}
				if strings.HasPrefix(name, prefix) {
					entries = append(entries, secrets.Entry{Name: name, Status: secrets.StatusActive})
				}
			}
		}
		// One ARN prefix has exactly one owner. Only look for shared
		// parameters if the caller's own parameters didn't match.
		if !qualified || len(entries) > 0 || input.Shared != nil {
			break
		}
		input.Shared = aws.Bool(true)
	}
	slices.SortFunc(entries, func(a, b secrets.Entry) int { return strings.Compare(a.Name, b.Name) })
	return entries, nil
}

// SplitReference separates a configured name or ARN from an optional
// :version or :label. Pass the result to Get if version is empty, or
// GetVersion otherwise.
func SplitReference(ref string) (name, version string, err error) {
	name = ref
	// The colons in an unversioned ARN all precede the parameter/ path.
	if i := strings.LastIndexAny(ref, ":/"); i >= 0 && ref[i] == ':' {
		name, version = ref[:i], ref[i+1:]
		if !validVersion(version) {
			return "", "", fmt.Errorf("%w: invalid parameter selector in %q", secrets.ErrInvalidName, ref)
		}
	}
	if _, err := readRegion(name); err != nil {
		return "", "", err
	}
	return name, version, nil
}

// parameterARN captures the region and rooted name or prefix of a parameter.
var parameterARN = regexp.MustCompile(`^arn:aws(-[a-z0-9-]+)?:ssm:([a-z0-9-]+):[0-9]{12}:parameter(/[a-zA-Z0-9_./-]*)$`)

// readRegion validates a read target and returns its region if explicit.
// PutParameter and DeleteParameter only accept names.
func readRegion(name string) (string, error) {
	if !strings.HasPrefix(name, "arn:") {
		return "", validName(name)
	}
	m := parameterARN.FindStringSubmatch(name)
	if m == nil || len(name) > 1011 {
		return "", fmt.Errorf("%w: invalid parameter ARN %q", secrets.ErrInvalidName, name)
	}
	return m[2], validName(m[3])
}

// label matches Parameter Store's label alphabet and length limit.
var label = regexp.MustCompile(`^[a-zA-Z_.-][a-zA-Z0-9_.-]{0,99}$`)

// validVersion accepts positive version numbers and non-reserved labels.
func validVersion(version string) bool {
	if n, err := strconv.ParseUint(version, 10, 63); err == nil {
		return n > 0
	}
	lower := strings.ToLower(version)
	return label.MatchString(version) && !strings.HasPrefix(lower, "aws") && !strings.HasPrefix(lower, "ssm")
}

// Limits on parameter names.
const (
	// maxLevels is the deepest a parameter's hierarchy can be.
	maxLevels = 15
	// maxNameLength is the most characters a parameter name can have: 1011
	// for the name and the ARN before it, less the shortest that ARN can
	// be, "arn:aws:ssm:" and a region, account and "parameter/". Parameter
	// Store checks the exact limit, which depends on the region.
	maxNameLength = 1011 - len("arn:aws:ssm:r:000000000000:parameter/")
)

// validName returns an error matching secrets.ErrInvalidName unless name
// is a parameter name: up to 15 non-empty levels of letters, digits and
// "_.-", separated by "/" and starting with one if there's more than one
// level, and not starting with "aws" or "ssm" in any case, which Parameter
// Store reserves.
func validName(name string) error {
	path, rooted := strings.CutPrefix(name, "/")
	levels := strings.Split(path, "/")
	ok := len(path) <= maxNameLength && len(levels) <= maxLevels && (rooted || len(levels) == 1)
	for _, level := range levels {
		ok = ok && level != ""
		for _, c := range []byte(level) {
			ok = ok && ('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("_.-", c) >= 0)
		}
	}
	first := strings.ToLower(path)
	if !ok || strings.HasPrefix(first, "aws") || strings.HasPrefix(first, "ssm") {
		return fmt.Errorf("%w: %q must be up to %d levels of letters, digits and \"_.-\", separated by \"/\" and starting with one if there's more than one level, no longer than %d characters, and not starting with \"aws\" or \"ssm\"", secrets.ErrInvalidName, name, maxLevels, maxNameLength)
	}
	return nil
}

// mapError wraps err with the secrets error it means, if any.
func mapError(err error) error {
	var (
		notFound        *types.ParameterNotFound
		versionNotFound *types.ParameterVersionNotFound
		exists          *types.ParameterAlreadyExists
	)
	switch {
	case errors.As(err, &notFound), errors.As(err, &versionNotFound):
		return fmt.Errorf("%w: %w", secrets.ErrNotFound, err)
	case errors.As(err, &exists):
		return fmt.Errorf("%w: %w", secrets.ErrAlreadyExists, err)
	}
	return err
}

// optional returns a pointer to s, or nil if s is empty, for optional SDK fields.
func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
