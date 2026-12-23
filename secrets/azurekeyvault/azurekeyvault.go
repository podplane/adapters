// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package azurekeyvault

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/runtime"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/security/keyvault/azsecrets"

	"github.com/podplane/adapters/secrets"
)

// Config configures a Store. Credentials come from the Azure SDK's default
// chain, such as environment variables, workload identity, managed identity
// and the Azure CLI, and are never read from configuration files.
type Config struct {
	// VaultURL is the vault's URL, such as https://my-vault.vault.azure.net.
	VaultURL string `json:"vault_url"`
}

// Store is a secrets.Archiver backed by Azure Key Vault.
type Store struct {
	client    *azsecrets.Client
	vaultURL  string
	newClient func(string) (*azsecrets.Client, error)
}

var _ secrets.Archiver = (*Store)(nil)

// PortableNames maps secret names to Key Vault names with each "/" as "--",
// so a/b is a--b. Secret names never have two hyphens in a row, so Key Vault
// names map back unambiguously. Names longer than Key Vault's 127
// characters once mapped are invalid.
var PortableNames = secrets.NameMapping{Separator: "--", MaxLength: maxNameLength}

// New returns a Store for cfg, with a client configured from it.
func New(_ context.Context, cfg Config) (*Store, error) {
	if cfg.VaultURL == "" {
		return nil, errors.New("azurekeyvault: vault URL is required")
	}
	cred, err := azidentity.NewDefaultAzureCredential(nil)
	if err != nil {
		return nil, fmt.Errorf("azurekeyvault: loading Azure credentials: %w", err)
	}
	return newStore(cfg.VaultURL, cred, nil)
}

// newStore shares the credential and transport across vaults.
func newStore(vaultURL string, cred azcore.TokenCredential, options *azsecrets.ClientOptions) (*Store, error) {
	newClient := func(url string) (*azsecrets.Client, error) {
		return azsecrets.NewClient(url, cred, options)
	}
	client, err := newClient(vaultURL)
	if err != nil {
		return nil, fmt.Errorf("azurekeyvault: %w", err)
	}
	return &Store{client: client, vaultURL: strings.TrimSuffix(vaultURL, "/"), newClient: newClient}, nil
}

// NewFromClient returns a Store that uses client for plain names only.
// The SDK exposes neither the client's vault URL nor its credential, so
// the Store can't verify or retarget a secret URL. Use New for URL support.
func NewFromClient(client *azsecrets.Client) *Store {
	return &Store{client: client}
}

// Only let a secret reference select an Azure Key Vault endpoint. Match the entire
// origin, excluding userinfo, ports, escapes, queries and fragments.
var vaultEndpoint = regexp.MustCompile(`^https://[a-zA-Z][a-zA-Z0-9-]{1,22}[a-zA-Z0-9]\.(?i:vault\.azure\.net|vault\.usgovcloudapi\.net|vault\.azure\.cn)$`)

// validVault checks the origin of a secret URL, not the configured endpoint.
func validVault(vault string) bool {
	return vaultEndpoint.MatchString(vault) && !strings.Contains(vault, "--")
}

// SplitReference separates a configuration reference into a plain name or
// unversioned secret URL and an optional version for GetVersion.
func SplitReference(ref string) (name, version string, err error) {
	vault, path, ok := strings.Cut(ref, "/secrets/")
	if !ok {
		if err := validName(ref); err != nil {
			return "", "", err
		}
		return ref, "", nil
	}
	id, version, versioned := strings.Cut(path, "/")
	if !validVault(vault) || validName(id) != nil || versioned && !validVersion(version) {
		return "", "", fmt.Errorf("%w: invalid Key Vault secret URL", secrets.ErrInvalidName)
	}
	return vault + "/secrets/" + id, version, nil
}

// target binds all requests for one operation to the same vault and local
// secret name, keeping the caller's identifier for the result.
type target struct {
	client   *azsecrets.Client
	name, id string
}

// resolve selects a client without changing the store's default vault.
func (s *Store) resolve(name string) (target, error) {
	_, version, err := SplitReference(name)
	if err != nil {
		return target{}, err
	}
	if version != "" {
		return target{}, fmt.Errorf("%w: pass the version separately to GetVersion", secrets.ErrInvalidName)
	}
	vault, id, ok := strings.Cut(name, "/secrets/")
	if !ok {
		return target{s.client, name, name}, nil
	}
	client, err := s.vaultClient(vault)
	if err != nil {
		return target{}, err
	}
	return target{client, name, id}, nil
}

// vaultClient opens a validated vault URL with the store's credentials.
func (s *Store) vaultClient(vault string) (*azsecrets.Client, error) {
	if s.newClient == nil {
		return nil, fmt.Errorf("%w: NewFromClient cannot resolve secret URLs; use New", secrets.ErrInvalidName)
	}
	if strings.EqualFold(vault, s.vaultURL) {
		return s.client, nil
	}
	return s.newClient(vault)
}

// Get returns a secret's current version. Read with secrets.Binary, it
// decodes a binary value's base64.
func (s *Store) Get(ctx context.Context, name string, options ...secrets.ReadOption) (secrets.Secret, error) {
	opts := secrets.NewReadOptions(options...)
	t, err := s.resolve(name)
	if err != nil {
		return secrets.Secret{}, fmt.Errorf("get: %w", err)
	}
	secret, err := t.get(ctx, "", opts)
	if err != nil {
		return secrets.Secret{}, fmt.Errorf("get %s: %w", name, err)
	}
	return secret, nil
}

// GetVersion returns one version of a secret. Read with secrets.Binary, it
// decodes a binary value's base64.
func (s *Store) GetVersion(ctx context.Context, name, version string, options ...secrets.ReadOption) (secrets.Secret, error) {
	opts := secrets.NewReadOptions(options...)
	t, err := s.resolve(name)
	if err != nil {
		return secrets.Secret{}, fmt.Errorf("get: %w", err)
	}
	if !validVersion(version) {
		// Key Vault would read the latest version for an empty one, and
		// treat a version with a "/" as a longer path.
		return secrets.Secret{}, fmt.Errorf("get %s version %s: %w", name, version, secrets.ErrNotFound)
	}
	secret, err := t.get(ctx, version, opts)
	if err != nil {
		return secrets.Secret{}, fmt.Errorf("get %s version %s: %w", name, version, err)
	}
	return secret, nil
}

// get reads a secret at version, or its current version if version is
// empty, decoding its base64 if opts.Binary is set.
func (t target) get(ctx context.Context, version string, opts secrets.ReadOptions) (secrets.Secret, error) {
	resp, err := t.client.GetSecret(ctx, t.id, version, nil)
	if err != nil {
		return secrets.Secret{}, t.mapError(ctx, err)
	}
	var value []byte
	if resp.Value != nil {
		value = []byte(*resp.Value)
	}
	if opts.Binary {
		if value, err = base64.StdEncoding.DecodeString(string(value)); err != nil {
			return secrets.Secret{}, fmt.Errorf("value isn't base64: %w", secrets.ErrInvalidValue)
		}
	}
	_, version = parseID(resp.ID)
	return secrets.Secret{Name: t.name, Value: value, Version: version}, nil
}

// Create creates a secret. Key Vault writes a secret whether or not it
// exists, so Create checks it doesn't first. Concurrent creates can all
// succeed, and the last one's value is current.
func (s *Store) Create(ctx context.Context, name string, value []byte, options ...secrets.WriteOption) (secrets.SecretInfo, error) {
	opts := secrets.NewWriteOptions(options...)
	t, err := s.resolve(name)
	if err != nil {
		return secrets.SecretInfo{}, fmt.Errorf("create: %w", err)
	}
	text, err := payload(value, opts)
	if err != nil {
		return secrets.SecretInfo{}, fmt.Errorf("create %s: %w", name, err)
	}
	_, err = t.client.GetSecret(ctx, t.id, "", nil)
	if err == nil {
		return secrets.SecretInfo{}, fmt.Errorf("create %s: %w", name, secrets.ErrAlreadyExists)
	}
	// Key Vault refuses to write a deleted secret, but Floci doesn't, so
	// check for one here too.
	if err := t.mapError(ctx, err); !errors.Is(err, secrets.ErrNotFound) {
		return secrets.SecretInfo{}, fmt.Errorf("create %s: %w", name, err)
	}
	info, err := t.set(ctx, text)
	if err != nil {
		return secrets.SecretInfo{}, fmt.Errorf("create %s: %w", name, err)
	}
	return info, nil
}

// Update writes an existing secret's new version. Key Vault would create a
// missing secret, so Update checks it exists first. A secret destroyed
// between the two requests is created again.
func (s *Store) Update(ctx context.Context, name string, value []byte, options ...secrets.WriteOption) (secrets.SecretInfo, error) {
	opts := secrets.NewWriteOptions(options...)
	t, err := s.resolve(name)
	if err != nil {
		return secrets.SecretInfo{}, fmt.Errorf("update: %w", err)
	}
	text, err := payload(value, opts)
	if err != nil {
		return secrets.SecretInfo{}, fmt.Errorf("update %s: %w", name, err)
	}
	if _, err := t.client.GetSecret(ctx, t.id, "", nil); err != nil {
		return secrets.SecretInfo{}, fmt.Errorf("update %s: %w", name, t.mapError(ctx, err))
	}
	info, err := t.set(ctx, text)
	if err != nil {
		return secrets.SecretInfo{}, fmt.Errorf("update %s: %w", name, err)
	}
	return info, nil
}

// set writes text as a secret's new version. Key Vault refuses to write a
// secret it's still deleting or purging, which takes a few seconds, so set
// retries until it can.
func (t target) set(ctx context.Context, text string) (secrets.SecretInfo, error) {
	var resp azsecrets.SetSecretResponse
	err := poll(ctx, func(ctx context.Context) (bool, error) {
		var err error
		resp, err = t.client.SetSecret(ctx, t.id, azsecrets.SetSecretParameters{Value: &text}, nil)
		if status, inner := responseError(err); status == http.StatusConflict && inner == objectIsBeingDeleted {
			return false, nil
		}
		return true, err
	})
	if err != nil {
		return secrets.SecretInfo{}, t.mapError(ctx, err)
	}
	_, version := parseID(resp.ID)
	return secrets.SecretInfo{Name: t.name, Version: version}, nil
}

// payload returns a write's value as Key Vault text: text as is, which must
// be valid UTF-8, or binary values as padded standard base64.
func payload(value []byte, opts secrets.WriteOptions) (string, error) {
	switch {
	case opts.Binary:
		return base64.StdEncoding.EncodeToString(value), nil
	case !utf8.Valid(value):
		return "", fmt.Errorf("text must be valid UTF-8: %w", secrets.ErrInvalidValue)
	}
	return string(value), nil
}

// Archive deletes a secret, which Key Vault keeps for the vault's retention
// period, and waits until the delete has finished.
func (s *Store) Archive(ctx context.Context, name string) error {
	t, err := s.resolve(name)
	if err != nil {
		return fmt.Errorf("archive: %w", err)
	}
	if _, err := t.client.DeleteSecret(ctx, t.id, nil); err != nil {
		if err := t.mapError(ctx, err); !errors.Is(err, secrets.ErrArchived) {
			return fmt.Errorf("archive %s: %w", name, err)
		}
		return nil
	}
	if err := t.waitArchived(ctx, true); err != nil {
		return fmt.Errorf("archive %s: %w", name, err)
	}
	return nil
}

// Restore recovers a deleted secret and waits until it can be read.
// Restoring an active secret succeeds.
func (s *Store) Restore(ctx context.Context, name string) error {
	t, err := s.resolve(name)
	if err != nil {
		return fmt.Errorf("restore: %w", err)
	}
	if _, err := t.client.RecoverDeletedSecret(ctx, t.id, nil); err != nil {
		if status, _ := responseError(err); status != http.StatusNotFound {
			return fmt.Errorf("restore %s: %w", name, err)
		}
		// Not archived, so succeed if it's active.
		if _, err := t.client.GetSecret(ctx, t.id, "", nil); err != nil {
			return fmt.Errorf("restore %s: %w", name, t.mapError(ctx, err))
		}
		return nil
	}
	err = poll(ctx, func(ctx context.Context) (bool, error) {
		_, err := t.client.GetSecret(ctx, t.id, "", nil)
		if status, _ := responseError(err); status == http.StatusNotFound {
			return false, nil
		}
		return true, err
	})
	if err != nil {
		return fmt.Errorf("restore %s: %w", name, err)
	}
	return nil
}

// Destroy deletes a secret if it's active, then purges it. It fails if the
// vault has purge protection.
func (s *Store) Destroy(ctx context.Context, name string) error {
	t, err := s.resolve(name)
	if err != nil {
		return fmt.Errorf("destroy: %w", err)
	}
	_, err = t.client.DeleteSecret(ctx, t.id, nil)
	if status, _ := responseError(err); err != nil && status != http.StatusNotFound {
		return fmt.Errorf("destroy %s: %w", name, err)
	}
	if err == nil {
		if err := t.waitArchived(ctx, true); err != nil {
			return fmt.Errorf("destroy %s: %w", name, err)
		}
	}
	if _, err := t.client.PurgeDeletedSecret(ctx, t.id, nil); err != nil {
		if status, _ := responseError(err); status == http.StatusNotFound {
			return fmt.Errorf("destroy %s: %w: %w", name, secrets.ErrNotFound, err)
		}
		return fmt.Errorf("destroy %s: %w", name, err)
	}
	if err := t.waitArchived(ctx, false); err != nil {
		return fmt.Errorf("destroy %s: %w", name, err)
	}
	return nil
}

// waitArchived waits until a secret's deleted state, which Key Vault
// updates a little after a delete or purge, is want.
func (t target) waitArchived(ctx context.Context, want bool) error {
	return poll(ctx, func(ctx context.Context) (bool, error) {
		archived, err := t.archived(ctx)
		return archived == want, err
	})
}

// archived reports whether a secret is deleted but not yet purged.
func (t target) archived(ctx context.Context) (bool, error) {
	_, err := t.client.GetDeletedSecret(ctx, t.id, nil)
	if status, _ := responseError(err); status == http.StatusNotFound {
		return false, nil
	}
	return err == nil, err
}

// List returns the secrets whose names start with prefix, including deleted
// ones, which are archived. Key Vault can't filter by name, so List reads
// every secret in the vault. It skips secrets that back certificates.
func (s *Store) List(ctx context.Context, prefix string) ([]secrets.Entry, error) {
	client, base := s.client, ""
	if strings.Contains(prefix, "/") {
		vault, id, ok := strings.Cut(prefix, "/secrets/")
		if !ok || !validVault(vault) || id != "" && validName(id) != nil {
			return nil, fmt.Errorf("list: %w: invalid Key Vault secret URL prefix", secrets.ErrInvalidName)
		}
		var err error
		client, err = s.vaultClient(vault)
		if err != nil {
			return nil, fmt.Errorf("list: %w", err)
		}
		base = vault + "/secrets/"
	}
	var entries []secrets.Entry
	// entry adds a listed secret to entries if its name starts with prefix.
	entry := func(id *azsecrets.ID, managed *bool, e secrets.Entry) {
		name, _ := parseID(id)
		if name != "" && strings.HasPrefix(base+name, prefix) && (managed == nil || !*managed) {
			e.Name = base + name
			entries = append(entries, e)
		}
	}
	for pages := client.NewListSecretPropertiesPager(nil); pages.More(); {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("list %s: %w", prefix, err)
		}
		for _, p := range page.Value {
			entry(p.ID, p.Managed, secrets.Entry{Status: secrets.StatusActive})
		}
	}
	for pages := client.NewListDeletedSecretPropertiesPager(nil); pages.More(); {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("list %s: %w", prefix, err)
		}
		for _, p := range page.Value {
			e := secrets.Entry{Status: secrets.StatusArchived}
			if p.ScheduledPurgeDate != nil {
				e.RestoreUntil = *p.ScheduledPurgeDate
			}
			entry(p.ID, p.Managed, e)
		}
	}
	slices.SortFunc(entries, func(a, b secrets.Entry) int { return strings.Compare(a.Name, b.Name) })
	return entries, nil
}

// maxNameLength is the most characters a Key Vault secret name can have.
const maxNameLength = 127

// validName returns an error matching secrets.ErrInvalidName unless name
// is a Key Vault name: 1 to 127 letters, digits and hyphens.
func validName(name string) error {
	ok := name != "" && len(name) <= maxNameLength
	for _, c := range []byte(name) {
		ok = ok && ('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '-')
	}
	if !ok {
		return fmt.Errorf("%w: %q must be 1 to %d letters, digits and hyphens", secrets.ErrInvalidName, name, maxNameLength)
	}
	return nil
}

// parseID returns the name and version in a Key Vault secret URL, such as
// https://my-vault.vault.azure.net/secrets/name/version. The SDK's own
// parser assumes the vault is at the URL's root, which Floci's isn't.
func parseID(id *azsecrets.ID) (name, version string) {
	if id == nil {
		return "", ""
	}
	u, err := url.Parse(string(*id))
	if err != nil {
		return "", ""
	}
	segments := strings.Split(strings.Trim(u.Path, "/"), "/")
	for i, segment := range segments {
		if (segment == "secrets" || segment == "deletedsecrets") && i+1 < len(segments) {
			name = segments[i+1]
			if i+2 < len(segments) {
				version = segments[i+2]
			}
			return name, version
		}
	}
	return "", ""
}

// validVersion reports whether version looks like a Key Vault version ID:
// 32 lowercase hex digits.
func validVersion(version string) bool {
	if len(version) != 32 {
		return false
	}
	for _, c := range []byte(version) {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// Key Vault's inner error codes for a 409 Conflict on a deleted secret.
const (
	// objectIsDeletedButRecoverable means the secret is deleted, and only
	// recovering or purging it frees the name.
	objectIsDeletedButRecoverable = "ObjectIsDeletedButRecoverable"
	// objectIsBeingDeleted means a delete or purge is still running.
	objectIsBeingDeleted = "ObjectIsBeingDeleted"
)

// mapError wraps err with the secrets error it means, if any. Key Vault
// answers 404 for a deleted secret as for a missing one, so a 404 costs a
// request to tell them apart.
func (t target) mapError(ctx context.Context, err error) error {
	status, inner := responseError(err)
	switch {
	case status == http.StatusConflict && inner == objectIsDeletedButRecoverable:
		return fmt.Errorf("%w: %w", secrets.ErrArchived, err)
	case status != http.StatusNotFound:
		return err
	}
	archived, lookupErr := t.archived(ctx)
	switch {
	case lookupErr != nil:
		return fmt.Errorf("%w (checking whether it's archived: %w)", err, lookupErr)
	case archived:
		return fmt.Errorf("%w: %w", secrets.ErrArchived, err)
	}
	return fmt.Errorf("%w: %w", secrets.ErrNotFound, err)
}

// responseError returns the HTTP status and inner error code of a Key Vault
// error response, or zeroes if err isn't one. The inner code is only in the
// response body, such as {"error":{"innererror":{"code":"..."}}}.
func responseError(err error) (status int, inner string) {
	var respErr *azcore.ResponseError
	if !errors.As(err, &respErr) {
		return 0, ""
	}
	if respErr.RawResponse != nil {
		body, _ := runtime.Payload(respErr.RawResponse)
		var e struct {
			Error struct {
				InnerError struct {
					Code string `json:"code"`
				} `json:"innererror"`
			} `json:"error"`
		}
		if json.Unmarshal(body, &e) == nil {
			inner = e.Error.InnerError.Code
		}
	}
	return respErr.StatusCode, inner
}

// Polling for Key Vault's deletes, recoveries and purges, which finish a
// few seconds after the request that starts them.
const (
	// pollInterval is how long to wait between checks.
	pollInterval = 500 * time.Millisecond
	// pollTimeout is how long to wait in all.
	pollTimeout = time.Minute
)

// poll calls done until it reports true or fails, for up to pollTimeout.
func poll(ctx context.Context, done func(ctx context.Context) (bool, error)) error {
	ctx, cancel := context.WithTimeout(ctx, pollTimeout)
	defer cancel()
	for {
		ok, err := done(ctx)
		if ok || err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for Key Vault to finish deleting or recovering: %w", ctx.Err())
		case <-time.After(pollInterval):
		}
	}
}
