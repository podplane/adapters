// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package secrets_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/podplane/adapters/secrets"
	"github.com/podplane/adapters/secrets/memory"
)

// TestSeparatorMapping checks names map to provider names and back, and
// that provider names a mapping wouldn't produce don't map back.
func TestSeparatorMapping(t *testing.T) {
	aws := secrets.NameMapping{Lead: "/", Separator: "/"}
	azure := secrets.NameMapping{Separator: "--", MaxLength: 10}
	tests := []struct {
		mapping            secrets.NameMapping
		name, providerName string
	}{
		{aws, "a/b-c", "/a/b-c"},
		{azure, "a/b-c", "a--b-c"},
		{secrets.NameMapping{Separator: "_"}, "a/b", "a_b"},
	}
	for _, tc := range tests {
		got, err := tc.mapping.ProviderName(tc.name)
		if err != nil || got != tc.providerName {
			t.Errorf("%+v.ProviderName(%q) = %q, %v, want %q", tc.mapping, tc.name, got, err, tc.providerName)
		}
		if name, ok := tc.mapping.Name(tc.providerName); !ok || name != tc.name {
			t.Errorf("%+v.Name(%q) = %q, %v, want %q", tc.mapping, tc.providerName, name, ok, tc.name)
		}
	}

	for _, providerName := range []string{"a/b", "/A/b", "/a//b"} {
		if name, ok := aws.Name(providerName); ok {
			t.Errorf("Name(%q) = %q, want no name", providerName, name)
		}
	}
	// a---b would map back to a/-b, which isn't valid, so it has no name.
	for _, providerName := range []string{"a---b", "a--", "--a", "A--b"} {
		if name, ok := azure.Name(providerName); ok {
			t.Errorf("Name(%q) = %q, want no name", providerName, name)
		}
	}
	if _, err := azure.ProviderName("abcd/efgh"); err != nil {
		t.Errorf("ProviderName of a name that maps to 10 bytes returned %v", err)
	}
	if _, err := azure.ProviderName("abcd/efghi"); !errors.Is(err, secrets.ErrInvalidName) {
		t.Errorf("ProviderName of a name that maps to 11 bytes returned %v, want ErrInvalidName", err)
	}
	if _, err := aws.ProviderName("Upper"); !errors.Is(err, secrets.ErrInvalidName) {
		t.Errorf("ProviderName of a name ValidateName rejects returned %v, want ErrInvalidName", err)
	}
}

// TestWithNameMapping checks the mapped store writes provider names and
// returns secret names.
func TestWithNameMapping(t *testing.T) {
	native := &memory.Store{}
	s := secrets.WithNameMapping(native, secrets.NameMapping{Lead: "/", Separator: "/"})
	info, err := s.Create(t.Context(), "a/b", []byte("v"), secrets.WriteOptions{})
	if err != nil || info.Name != "a/b" {
		t.Fatalf("Create returned %+v, %v, want name a/b", info, err)
	}
	if got, err := native.Get(t.Context(), "/a/b"); err != nil || string(got.Value) != "v" {
		t.Errorf("the provider's /a/b holds %q, %v, want %q", got.Value, err, "v")
	}
	if got, err := s.Get(t.Context(), "a/b"); err != nil || got.Name != "a/b" {
		t.Errorf("Get returned %+v, %v, want name a/b", got, err)
	}
	if _, err := s.Get(t.Context(), "/a/b"); !errors.Is(err, secrets.ErrInvalidName) {
		t.Errorf("Get of a provider name returned %v, want ErrInvalidName", err)
	}
}

// TestWithNameMappingList checks List matches the secret name prefix, not
// just the provider's, skips provider names that don't map back, and sorts
// by secret name.
func TestWithNameMappingList(t *testing.T) {
	native := &memory.Store{}
	for _, name := range []string{"a--b", "a-c", "a0", "A-d"} {
		if _, err := native.Create(t.Context(), name, []byte("v"), secrets.WriteOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	s := secrets.WithNameMapping(native, secrets.NameMapping{Separator: "--"})
	tests := map[string][]string{
		// The provider prefix a- matches a--b, which is a/b.
		"a-": {"a-c"},
		// "/" sorts before "0", though "-" in a--b sorts after it.
		"a": {"a-c", "a/b", "a0"},
	}
	for prefix, want := range tests {
		got, err := s.List(t.Context(), prefix)
		var names []string
		for _, e := range got {
			names = append(names, e.Name)
		}
		if err != nil || !slices.Equal(names, want) {
			t.Errorf("List(%q) returned %q, %v, want %q", prefix, names, err, want)
		}
	}
}

// TestWithNameMappingArchiver checks the mapped store archives only when
// the store it wraps does.
func TestWithNameMappingArchiver(t *testing.T) {
	mapping := secrets.NameMapping{Separator: "/"}
	native := &memory.Store{}
	s := secrets.WithNameMapping(native, mapping)
	if !secrets.Supports(s, secrets.FeatureArchive) {
		t.Fatal("wrapping an Archiver doesn't support archiving")
	}
	if _, err := s.Create(t.Context(), "a/b", []byte("v"), secrets.WriteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := secrets.Archive(t.Context(), s, "a/b"); err != nil {
		t.Fatal(err)
	}
	if _, err := native.Get(t.Context(), "a/b"); !errors.Is(err, secrets.ErrArchived) {
		t.Errorf("Get on the provider after Archive returned %v, want ErrArchived", err)
	}
	if err := secrets.Archive(t.Context(), s, "A/b"); !errors.Is(err, secrets.ErrInvalidName) {
		t.Errorf("Archive of an invalid name returned %v, want ErrInvalidName", err)
	}

	plain := secrets.WithNameMapping(basic{native}, mapping)
	if secrets.Supports(plain, secrets.FeatureArchive) {
		t.Error("wrapping a Store that can't archive supports archiving")
	}
	if err := secrets.Archive(t.Context(), plain, "a/b"); !errors.Is(err, secrets.ErrArchiveUnsupported) {
		t.Errorf("Archive returned %v, want ErrArchiveUnsupported", err)
	}
}
