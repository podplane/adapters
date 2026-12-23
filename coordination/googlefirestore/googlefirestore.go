// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package googlefirestore

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"time"

	"cloud.google.com/go/firestore"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/podplane/adapters/coordination"
)

// Config configures a Store. Credentials come from Application Default
// Credentials, such as GOOGLE_APPLICATION_CREDENTIALS or the metadata
// server, and are never read from configuration files.
type Config struct {
	// Project is the Google Cloud project's ID.
	Project string `json:"project"`
	// Database is the Firestore database's ID. It defaults to "(default)".
	Database string `json:"database"`
	// Collection is the collection that holds the records.
	Collection string `json:"collection"`
}

// Store is a coordination.Store backed by a Firestore collection.
type Store struct {
	client     *firestore.Client
	collection *firestore.CollectionRef
	// owned means Close closes client, which New created.
	owned bool
}

var _ coordination.Store = (*Store)(nil)

// Field names in each record's document.
const (
	keyField   = "key"
	valueField = "value"
	tokenField = "token"
)

// New returns a Store for cfg, with a new client. Close it when done. The
// client uses the emulator FIRESTORE_EMULATOR_HOST names, if it's set.
func New(ctx context.Context, cfg Config) (*Store, error) {
	if cfg.Project == "" {
		return nil, errors.New("googlefirestore: project is required")
	}
	if cfg.Collection == "" {
		return nil, errors.New("googlefirestore: collection is required")
	}
	client, err := firestore.NewClientWithDatabase(ctx, cfg.Project, cmp.Or(cfg.Database, firestore.DefaultDatabaseID))
	if err != nil {
		return nil, fmt.Errorf("googlefirestore: creating client: %w", err)
	}
	s := NewFromClient(client, cfg.Collection)
	s.owned = true
	return s, nil
}

// NewFromClient returns a Store for collection that uses client, and its
// project and database. Closing the Store doesn't close client.
func NewFromClient(client *firestore.Client, collection string) *Store {
	return &Store{client: client, collection: client.Collection(collection)}
}

// Close closes the client if New created it.
func (s *Store) Close() error {
	if !s.owned {
		return nil
	}
	return s.client.Close()
}

// Get returns a record's current version.
func (s *Store) Get(ctx context.Context, key string) (coordination.Record, error) {
	if err := coordination.ValidateKey(key); err != nil {
		return coordination.Record{}, fmt.Errorf("get: %w", err)
	}
	doc, err := s.docRef(key).Get(ctx)
	if status.Code(err) == codes.NotFound {
		return coordination.Record{}, fmt.Errorf("get %s: %w: %w", key, coordination.ErrNotFound, err)
	}
	if err != nil {
		return coordination.Record{}, fmt.Errorf("get %s: %w", key, err)
	}
	value, err := doc.DataAt(valueField)
	if err != nil {
		return coordination.Record{}, fmt.Errorf("get %s: %w", key, err)
	}
	data, ok := value.([]byte)
	if !ok && value != nil {
		return coordination.Record{}, fmt.Errorf("get %s: document's %s field is %T, not bytes", key, valueField, value)
	}
	return coordination.Record{Key: key, Value: data, Version: version(doc.UpdateTime)}, nil
}

// Put writes a record as a document holding a new random token, so every
// write changes it. Firestore's client retries a commit whose response is
// lost: if a retried conditional write fails its condition, but the
// document holds this Put's token, an earlier attempt succeeded, so Put
// succeeds.
func (s *Store) Put(ctx context.Context, key string, value []byte, options ...coordination.PutOption) (coordination.RecordInfo, error) {
	opts := coordination.NewPutOptions(options...)
	if err := coordination.ValidatePut(key, value, opts); err != nil {
		return coordination.RecordInfo{}, fmt.Errorf("put: %w", err)
	}
	token := rand.Text()
	result, err := s.write(ctx, key, value, token, opts)
	if code := status.Code(err); code == codes.AlreadyExists || code == codes.FailedPrecondition || code == codes.NotFound {
		return s.checkToken(ctx, key, token, err)
	}
	if err != nil {
		return coordination.RecordInfo{}, fmt.Errorf("put %s: %w", key, err)
	}
	return coordination.RecordInfo{Key: key, Version: version(result.UpdateTime)}, nil
}

// write writes value and token to key's document with the Firestore call
// whose precondition matches opts: Create for IfNotExist, Update with a last
// update time for IfMatch, and Set otherwise.
func (s *Store) write(ctx context.Context, key string, value []byte, token string, opts coordination.PutOptions) (*firestore.WriteResult, error) {
	doc := s.docRef(key)
	switch {
	case opts.IfNotExist:
		return doc.Create(ctx, map[string]any{keyField: key, valueField: value, tokenField: token})
	case opts.IfMatch != "":
		updated, err := time.Parse(time.RFC3339Nano, string(opts.IfMatch))
		if err != nil {
			// It isn't a version this store returned, so it can't match.
			return nil, fmt.Errorf("version %q isn't a Firestore update time: %w", opts.IfMatch, coordination.ErrPreconditionFailed)
		}
		return doc.Update(ctx, []firestore.Update{{Path: valueField, Value: value}, {Path: tokenField, Value: token}}, firestore.LastUpdateTime(updated))
	default:
		return doc.Set(ctx, map[string]any{keyField: key, valueField: value, tokenField: token})
	}
}

// checkToken handles a Put whose condition failed with err. If key's
// document holds token, an earlier attempt of the Put wrote it, and it
// returns that version. Otherwise it returns ErrPreconditionFailed.
func (s *Store) checkToken(ctx context.Context, key, token string, err error) (coordination.RecordInfo, error) {
	doc, getErr := s.docRef(key).Get(ctx)
	switch {
	case status.Code(getErr) == codes.NotFound:
	case getErr != nil:
		return coordination.RecordInfo{}, fmt.Errorf("put %s: reading the record after its condition failed (%w): %w", key, err, getErr)
	default:
		if stored, _ := doc.DataAt(tokenField); stored == token {
			return coordination.RecordInfo{Key: key, Version: version(doc.UpdateTime)}, nil
		}
	}
	return coordination.RecordInfo{}, fmt.Errorf("put %s: %w: %w", key, coordination.ErrPreconditionFailed, err)
}

// Delete deletes a record.
func (s *Store) Delete(ctx context.Context, key string) error {
	if err := coordination.ValidateKey(key); err != nil {
		return fmt.Errorf("delete: %w", err)
	}
	if _, err := s.docRef(key).Delete(ctx); err != nil {
		return fmt.Errorf("delete %s: %w", key, err)
	}
	return nil
}

// docRef returns a reference to key's document. Its ID is key in unpadded
// base64url, which never contains "/", is never "." or "..", and never
// matches "__.*__", because "__" would decode to a first byte of 0xFF,
// which UTF-8 keys don't have. A key of MaxKeyLength bytes makes a 683-byte
// ID, within Firestore's 1500.
func (s *Store) docRef(key string) *firestore.DocumentRef {
	return s.collection.Doc(base64.RawURLEncoding.EncodeToString([]byte(key)))
}

// version returns the Version for a document's update time.
func version(t time.Time) coordination.Version {
	return coordination.Version(t.UTC().Format(time.RFC3339Nano))
}
