// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package secrets_test

import (
	"errors"
	"testing"

	"github.com/podplane/adapters/secrets"
	"github.com/podplane/adapters/secrets/memory"
	"github.com/podplane/adapters/secrets/secretstest"
)

// basic hides a store's optional interfaces, as a store that can't archive
// would.
type basic struct{ secrets.Store }

// TestWithoutArchive checks the conformance tests pass for a store that
// can't archive, which they check reports so.
func TestWithoutArchive(t *testing.T) {
	secretstest.Run(t, basic{&memory.Store{}}, memory.PortableNames, secretstest.Options{})
}

// TestArchiveHelpers checks Supports, Archive and Restore use a store's
// Archiver, and report a wrapper that hides it as unsupported.
func TestArchiveHelpers(t *testing.T) {
	tests := []struct {
		name string
		wrap func(secrets.Store) secrets.Store
		want bool
	}{
		{"native", func(s secrets.Store) secrets.Store { return s }, true},
		{"hidden", func(s secrets.Store) secrets.Store { return basic{s} }, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			inner := &memory.Store{}
			s := tc.wrap(inner)
			if _, err := s.Create(t.Context(), "app/key", []byte("v"), secrets.WriteOptions{}); err != nil {
				t.Fatal(err)
			}
			if got := secrets.Supports(s, secrets.FeatureArchive); got != tc.want {
				t.Errorf("Supports = %t, want %t", got, tc.want)
			}
			archiveErr := secrets.Archive(t.Context(), s, "app/key")
			_, getErr := inner.Get(t.Context(), "app/key")
			restoreErr := secrets.Restore(t.Context(), s, "app/key")
			if !tc.want {
				if !errors.Is(archiveErr, secrets.ErrArchiveUnsupported) || !errors.Is(restoreErr, secrets.ErrRestoreUnsupported) {
					t.Errorf("Archive and Restore returned %v and %v, want ErrArchiveUnsupported and ErrRestoreUnsupported", archiveErr, restoreErr)
				}
				return
			}
			if archiveErr != nil || !errors.Is(getErr, secrets.ErrArchived) || restoreErr != nil {
				t.Errorf("Archive, Get and Restore returned %v, %v and %v, want the secret archived, then restored", archiveErr, getErr, restoreErr)
			}
		})
	}
	if secrets.Supports(&memory.Store{}, secrets.Feature(0)) {
		t.Error("Supports reported an unknown feature as supported")
	}
}
