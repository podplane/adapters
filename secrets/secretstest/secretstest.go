// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package secretstest

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/podplane/adapters/secrets"
)

// Options describes how the store under test differs between providers.
// Whether it can archive comes from secrets.Supports.
type Options struct {
	// Base64Binary means the store only holds text, so it stores binary
	// values as padded standard base64, and Get returns the base64 text
	// undecoded.
	Base64Binary bool
	// DestroyArchivedOnly means Destroy returns secrets.ErrActive for a
	// secret that isn't archived.
	DestroyArchivedOnly bool
	// NonAtomicCreate means Create checks the secret doesn't exist, then
	// writes it, so concurrent creates can all succeed. ConcurrentCreate
	// then only checks that at least one did.
	NonAtomicCreate bool
}

// Run checks s against the secrets.Store contract, through
// secrets.WithNameMapping with mapping, the one s's adapter provides. It
// also checks s takes and returns its provider's own names. Every test uses
// its own random name prefix of lowercase letters, digits and hyphens, and
// destroys the secrets it creates, so s can be a shared store, and Run can
// be called more than once against it.
func Run(t *testing.T, s secrets.Store, mapping secrets.NameMapper, opts Options) {
	t.Helper()
	native := s
	s = secrets.WithNameMapping(native, mapping)
	tests := []struct {
		name string
		test func(t *testing.T, s secrets.Store, prefix string, opts Options)
	}{
		{"CreateGet", testCreateGet},
		{"Versions", testVersions},
		{"NotFound", testNotFound},
		{"CreateExisting", testCreateExisting},
		{"ConcurrentCreate", testConcurrentCreate},
		{"Destroy", testDestroy},
		{"Archive", testArchive},
		{"List", testList},
		{"TextValues", testTextValues},
		{"BinaryValues", testBinaryValues},
		{"NestedNames", testNestedNames},
		{"InvalidNames", testInvalidNames},
	}
	run := strings.ToLower(rand.Text()[:8])
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.test(t, s, "secretstest-"+run+"-"+strings.ToLower(tc.name)+"-", opts)
		})
	}
	t.Run("NativeNames", func(t *testing.T) {
		t.Parallel()
		testNativeNames(t, native, mapping, "secretstest-"+run+"-nativenames-", opts)
	})
}

// testNativeNames checks the store takes and returns provider names, and
// that the mapped store's List skips provider names the mapping can't map
// back, such as those another tool created.
func testNativeNames(t *testing.T, native secrets.Store, mapping secrets.NameMapper, prefix string, opts Options) {
	mapped := secrets.WithNameMapping(native, mapping)
	name := prefix + "dir/secret"
	id, err := mapping.ProviderName(name)
	if err != nil {
		t.Fatalf("ProviderName(%q): %v", name, err)
	}
	mustCreate(t, mapped, name, "mapped", opts)
	got, err := native.Get(t.Context(), id)
	if err != nil || got.Name != id || string(got.Value) != "mapped" {
		t.Errorf("Get(%q) on the provider returned %q holding %q, %v, want %q holding %q", id, got.Name, got.Value, err, id, "mapped")
	}
	if got := names(mustList(t, native, mapping.ProviderPrefix(prefix))); !slices.Contains(got, id) {
		t.Errorf("List(%q) on the provider returned %q, want it to include %q", mapping.ProviderPrefix(prefix), got, id)
	}

	// Upper case is a valid provider name, but never a valid secret name.
	foreign, err := mapping.ProviderName(prefix + "foreign")
	if err != nil {
		t.Fatalf("ProviderName(%q): %v", prefix+"foreign", err)
	}
	foreign = strings.ToUpper(foreign)
	if _, err := native.Create(t.Context(), foreign, []byte("foreign")); err != nil {
		t.Fatalf("Create(%q) on the provider: %v", foreign, err)
	}
	cleanup(t, native, foreign, opts)
	if got := names(mustList(t, mapped, prefix)); !slices.Equal(got, []string{name}) {
		t.Errorf("List(%q) returned %q, want only %q", prefix, got, name)
	}
}

// testCreateGet checks a created secret reads back with the version Create
// returned.
func testCreateGet(t *testing.T, s secrets.Store, prefix string, opts Options) {
	name := prefix + "secret"
	created := mustCreate(t, s, name, "hello", opts)
	if created.Name != name || created.Version == "" {
		t.Errorf("Create returned name %q and version %q, want %q and a version", created.Name, created.Version, name)
	}
	got := mustGet(t, s, name)
	if got.Name != name || string(got.Value) != "hello" || got.Version != created.Version {
		t.Errorf("Get returned %q with value %q and version %q, want %q, %q and %q", got.Name, got.Value, got.Version, name, "hello", created.Version)
	}
}

// testVersions checks each update makes a new version that GetVersion can
// still read, and that versions don't cross between secrets.
func testVersions(t *testing.T, s secrets.Store, prefix string, opts Options) {
	name := prefix + "secret"
	first := mustCreate(t, s, name, "first", opts).Version
	updated, err := s.Update(t.Context(), name, []byte("second"))
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	second := updated.Version
	if updated.Name != name || first == second {
		t.Fatalf("Update returned name %q and version %q, want %q and a version other than Create's %q", updated.Name, second, name, first)
	}
	if got := mustGet(t, s, name); string(got.Value) != "second" || got.Version != second {
		t.Errorf("Get returned %q at version %q, want the latest, %q at version %q", got.Value, got.Version, "second", second)
	}
	got, err := s.GetVersion(t.Context(), name, first)
	if err != nil {
		t.Fatalf("GetVersion(%q): %v", first, err)
	}
	if got.Name != name || string(got.Value) != "first" || got.Version != first {
		t.Errorf("GetVersion returned %q with value %q and version %q, want %q, %q and %q", got.Name, got.Value, got.Version, name, "first", first)
	}

	// A version from another secret doesn't belong to this one. Other has
	// only one version, so it has no second whatever the numbering.
	other := prefix + "other"
	mustCreate(t, s, other, "other", opts)
	if _, err := s.GetVersion(t.Context(), other, second); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("GetVersion with another secret's version returned %v, want ErrNotFound", err)
	}
}

// testNotFound checks every method returns ErrNotFound for a missing
// secret.
func testNotFound(t *testing.T, s secrets.Store, prefix string, opts Options) {
	name := prefix + "missing"
	if _, err := s.Get(t.Context(), name); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("Get returned %v, want ErrNotFound", err)
	}
	version := mustCreate(t, s, prefix+"existing", "x", opts).Version
	if _, err := s.GetVersion(t.Context(), name, version); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("GetVersion returned %v, want ErrNotFound", err)
	}
	if _, err := s.Update(t.Context(), name, []byte("x")); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("Update returned %v, want ErrNotFound", err)
	}
	if _, err := s.Get(t.Context(), name); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("Get after a failed Update returned %v, want ErrNotFound, so Update didn't create it", err)
	}
	if err := s.Destroy(t.Context(), name); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("Destroy returned %v, want ErrNotFound", err)
	}
	if !secrets.Supports(s, secrets.FeatureArchive) {
		return
	}
	if err := secrets.Archive(t.Context(), s, name); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("Archive returned %v, want ErrNotFound", err)
	}
	if err := secrets.Restore(t.Context(), s, name); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("Restore returned %v, want ErrNotFound", err)
	}
}

// testCreateExisting checks Create leaves an existing secret alone.
func testCreateExisting(t *testing.T, s secrets.Store, prefix string, opts Options) {
	name := prefix + "secret"
	created := mustCreate(t, s, name, "first", opts)
	if _, err := s.Create(t.Context(), name, []byte("second")); !errors.Is(err, secrets.ErrAlreadyExists) {
		t.Errorf("creating %s again returned %v, want ErrAlreadyExists", name, err)
	}
	if got := mustGet(t, s, name); string(got.Value) != "first" || got.Version != created.Version {
		t.Errorf("%s holds %q at version %q after a failed create, want %q at %q", name, got.Value, got.Version, "first", created.Version)
	}
}

// testConcurrentCreate checks exactly one of several racing creates wins.
func testConcurrentCreate(t *testing.T, s secrets.Store, prefix string, opts Options) {
	name := prefix + "secret"
	const writers = 4
	errs := make([]error, writers)
	var start, done sync.WaitGroup
	start.Add(1)
	for i := range writers {
		done.Go(func() {
			start.Wait()
			_, errs[i] = s.Create(t.Context(), name, []byte{byte('a' + i)})
		})
	}
	start.Done()
	done.Wait()
	cleanup(t, s, name, opts)
	var wins int
	for _, err := range errs {
		switch {
		case err == nil:
			wins++
		case !errors.Is(err, secrets.ErrAlreadyExists):
			t.Errorf("a losing create returned %v, want ErrAlreadyExists", err)
		}
	}
	switch {
	case wins == 0:
		t.Error("no concurrent create of one secret succeeded, want at least 1")
	case wins > 1 && !opts.NonAtomicCreate:
		t.Errorf("%d concurrent creates of one secret succeeded, want exactly 1", wins)
	}
}

// testDestroy checks Destroy removes every version, so the name can be
// created again from scratch.
func testDestroy(t *testing.T, s secrets.Store, prefix string, opts Options) {
	name := prefix + "secret"
	mustCreate(t, s, name, "x", opts)
	if _, err := s.Update(t.Context(), name, []byte("y")); err != nil {
		t.Fatalf("Update: %v", err)
	}
	if opts.DestroyArchivedOnly {
		if err := s.Destroy(t.Context(), name); !errors.Is(err, secrets.ErrActive) {
			t.Fatalf("Destroy of an active secret returned %v, want ErrActive", err)
		}
		if got := mustGet(t, s, name); string(got.Value) != "y" {
			t.Errorf("%s holds %q after a refused Destroy, want %q", name, got.Value, "y")
		}
		mustArchive(t, s, name)
	}
	if err := s.Destroy(t.Context(), name); err != nil {
		t.Fatalf("Destroy: %v", err)
	}
	if _, err := s.Get(t.Context(), name); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("Get after Destroy returned %v, want ErrNotFound", err)
	}
	if entries := mustList(t, s, prefix); len(entries) != 0 {
		t.Errorf("List after Destroy returned %v, want nothing", entries)
	}
	mustCreate(t, s, name, "z", opts)
	if got := mustGet(t, s, name); string(got.Value) != "z" {
		t.Errorf("%s holds %q after creating it again, want %q", name, got.Value, "z")
	}
}

// testArchive checks an archived secret can't be read or written until it's
// restored, and shows as archived in List. A store that can't archive must
// say so through secrets.Archive and secrets.Restore.
func testArchive(t *testing.T, s secrets.Store, prefix string, opts Options) {
	name := prefix + "secret"
	mustCreate(t, s, name, "kept", opts)
	if !secrets.Supports(s, secrets.FeatureArchive) {
		if err := secrets.Archive(t.Context(), s, name); !errors.Is(err, secrets.ErrArchiveUnsupported) {
			t.Errorf("Archive returned %v, want ErrArchiveUnsupported", err)
		}
		if err := secrets.Restore(t.Context(), s, name); !errors.Is(err, secrets.ErrRestoreUnsupported) {
			t.Errorf("Restore returned %v, want ErrRestoreUnsupported", err)
		}
		return
	}

	mustArchive(t, s, name)
	if err := secrets.Archive(t.Context(), s, name); err != nil {
		t.Errorf("archiving an archived secret returned %v, want nil", err)
	}
	if _, err := s.Get(t.Context(), name); !errors.Is(err, secrets.ErrArchived) {
		t.Errorf("Get of an archived secret returned %v, want ErrArchived", err)
	}
	if _, err := s.Create(t.Context(), name, []byte("new")); !errors.Is(err, secrets.ErrArchived) {
		t.Errorf("Create of an archived secret returned %v, want ErrArchived", err)
	}
	if _, err := s.Update(t.Context(), name, []byte("new")); !errors.Is(err, secrets.ErrArchived) {
		t.Errorf("Update of an archived secret returned %v, want ErrArchived", err)
	}
	if got := mustList(t, s, prefix); len(got) != 1 || got[0].Name != name || got[0].Status != secrets.StatusArchived {
		t.Errorf("List of an archived secret returned %v, want %s archived", got, name)
	}

	if err := secrets.Restore(t.Context(), s, name); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if err := secrets.Restore(t.Context(), s, name); err != nil {
		t.Errorf("restoring an active secret returned %v, want nil", err)
	}
	if got := mustGet(t, s, name); string(got.Value) != "kept" {
		t.Errorf("%s holds %q after Restore, want %q", name, got.Value, "kept")
	}
	if got := mustList(t, s, prefix); len(got) != 1 || got[0].Status != secrets.StatusActive {
		t.Errorf("List of a restored secret returned %v, want %s active", got, name)
	}
	if _, err := s.Update(t.Context(), name, []byte("after")); err != nil {
		t.Errorf("Update after Restore: %v", err)
	}
}

// testList checks List returns only secrets with the prefix, in order, as
// active.
func testList(t *testing.T, s secrets.Store, prefix string, opts Options) {
	want := []string{prefix + "a", prefix + "b-1", prefix + "b-2"}
	for _, name := range append(slices.Clone(want), strings.TrimSuffix(prefix, "-")+"x-outside") {
		mustCreate(t, s, name, name, opts)
	}
	for p, want := range map[string][]string{prefix: want, prefix + "b": want[1:]} {
		got := mustList(t, s, p)
		if !slices.Equal(names(got), want) {
			t.Errorf("List(%q) returned %v, want %q", p, got, want)
		}
		for _, e := range got {
			if e.Status != secrets.StatusActive || !e.RestoreUntil.IsZero() {
				t.Errorf("List(%q) returned %s as %s, restorable until %v, want active with no deadline", p, e.Name, e.Status, e.RestoreUntil)
			}
		}
	}
}

// testTextValues checks multiline, Unicode, JSON and long text round-trips
// unchanged, on create and on update.
func testTextValues(t *testing.T, s secrets.Store, prefix string, opts Options) {
	values := map[string]string{
		"multiline": "-----BEGIN KEY-----\nabc\ndef\n-----END KEY-----\n",
		"unicode":   "café ß 日本 🔑",
		"json":      `{"user":"admin","password":"p@ss w0rd"}`,
		"spaces":    "  padded value \t",
		"long":      strings.Repeat("0123456789abcdef", 128), // 2 KiB.
	}
	for suffix, value := range values {
		name := prefix + suffix
		mustCreate(t, s, name, value, opts)
		if got := mustGet(t, s, name); string(got.Value) != value {
			t.Errorf("%s holds %q, want %q", name, got.Value, value)
		}
		if _, err := s.Update(t.Context(), name, []byte(value+"!")); err != nil {
			t.Fatalf("Update(%q): %v", name, err)
		}
		if got := mustGet(t, s, name); string(got.Value) != value+"!" {
			t.Errorf("%s holds %q after Update, want %q", name, got.Value, value+"!")
		}
	}
}

// testBinaryValues checks text writes reject invalid UTF-8, and binary
// writes store any bytes: unchanged, or as base64 in a text-only store.
// Binary reads return the original bytes on every store.
func testBinaryValues(t *testing.T, s secrets.Store, prefix string, opts Options) {
	name := prefix + "secret"
	value := []byte{0x00, 0xff, 0xfe, 0x80, 'k', 'e', 'y'}
	if _, err := s.Create(t.Context(), name, value); !errors.Is(err, secrets.ErrInvalidValue) {
		t.Errorf("creating invalid UTF-8 as text returned %v, want ErrInvalidValue", err)
	}
	if _, err := s.Get(t.Context(), name); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("Get after a rejected Create returned %v, want ErrNotFound", err)
	}

	binary := secrets.Binary()
	info, err := s.Create(t.Context(), name, value, binary)
	if err != nil {
		t.Fatalf("creating a binary value: %v", err)
	}
	cleanup(t, s, name, opts)
	if got, want := mustGet(t, s, name).Value, stored(value, opts); !bytes.Equal(got, want) {
		t.Errorf("%s holds %q after a binary Create, want %q", name, got, want)
	}
	if got, err := s.Get(t.Context(), name, binary); err != nil || !bytes.Equal(got.Value, value) {
		t.Errorf("binary Get returned %q and %v, want %q", got.Value, err, value)
	}
	if got, err := s.GetVersion(t.Context(), name, info.Version, binary); err != nil || !bytes.Equal(got.Value, value) {
		t.Errorf("binary GetVersion returned %q and %v, want %q", got.Value, err, value)
	}
	if _, err := s.Update(t.Context(), name, value[1:]); !errors.Is(err, secrets.ErrInvalidValue) {
		t.Errorf("updating with invalid UTF-8 as text returned %v, want ErrInvalidValue", err)
	}

	// Binary mode applies to text too, so a text-only store encodes it.
	text := []byte("text written as binary")
	if _, err := s.Update(t.Context(), name, text, binary); err != nil {
		t.Fatalf("updating with a binary value: %v", err)
	}
	if got, want := mustGet(t, s, name).Value, stored(text, opts); !bytes.Equal(got, want) {
		t.Errorf("%s holds %q after a binary Update, want %q", name, got, want)
	}

	// Text that isn't base64 can't be read as binary from a text-only store.
	if _, err := s.Update(t.Context(), name, text); err != nil {
		t.Fatalf("updating with a text value: %v", err)
	}
	got, err := s.Get(t.Context(), name, binary)
	switch {
	case opts.Base64Binary && !errors.Is(err, secrets.ErrInvalidValue):
		t.Errorf("binary Get of text that isn't base64 returned %v, want ErrInvalidValue", err)
	case !opts.Base64Binary && (err != nil || !bytes.Equal(got.Value, text)):
		t.Errorf("binary Get of text returned %q and %v, want %q", got.Value, err, text)
	}
}

// stored returns what Get returns for value written in binary mode.
func stored(value []byte, opts Options) []byte {
	if opts.Base64Binary {
		return []byte(base64.StdEncoding.EncodeToString(value))
	}
	return value
}

// testNestedNames checks names with several segments round-trip, and that
// List matches prefixes within and across segments.
func testNestedNames(t *testing.T, s secrets.Store, prefix string, opts Options) {
	dir := prefix + "dir"
	want := []string{dir + "/one", dir + "/sub/two"}
	for _, name := range append(slices.Clone(want), prefix+"other") {
		mustCreate(t, s, name, name, opts)
		if got := mustGet(t, s, name); got.Name != name || string(got.Value) != name {
			t.Errorf("Get(%q) returned %q holding %q, want the same name and value", name, got.Name, got.Value)
		}
	}
	for _, p := range []string{dir + "/", dir, prefix + "di"} {
		if got := names(mustList(t, s, p)); !slices.Equal(got, want) {
			t.Errorf("List(%q) returned %q, want %q", p, got, want)
		}
	}
	if got := names(mustList(t, s, dir+"/sub/")); !slices.Equal(got, want[1:]) {
		t.Errorf("List(%q) returned %q, want %q", dir+"/sub/", got, want[1:])
	}
}

// testInvalidNames checks every method rejects names ValidateName rejects,
// before writing anything.
func testInvalidNames(t *testing.T, s secrets.Store, prefix string, _ Options) {
	ctx := t.Context()
	for _, name := range []string{"", prefix + "Upper", prefix + "under_score", prefix + "a//b", "/" + prefix + "lead", prefix + "trail-", prefix + "a--b"} {
		calls := map[string]func() error{
			"Create":     func() error { _, err := s.Create(ctx, name, []byte("x")); return err },
			"Update":     func() error { _, err := s.Update(ctx, name, []byte("x")); return err },
			"Get":        func() error { _, err := s.Get(ctx, name); return err },
			"GetVersion": func() error { _, err := s.GetVersion(ctx, name, "1"); return err },
			"Destroy":    func() error { return s.Destroy(ctx, name) },
		}
		if secrets.Supports(s, secrets.FeatureArchive) {
			calls["Archive"] = func() error { return secrets.Archive(ctx, s, name) }
			calls["Restore"] = func() error { return secrets.Restore(ctx, s, name) }
		}
		for method, call := range calls {
			if err := call(); !errors.Is(err, secrets.ErrInvalidName) {
				t.Errorf("%s(%q) returned %v, want ErrInvalidName", method, name, err)
			}
		}
	}
}

// mustCreate creates a secret holding text, destroying it when the test
// ends.
func mustCreate(t *testing.T, s secrets.Store, name, value string, opts Options) secrets.SecretInfo {
	t.Helper()
	info, err := s.Create(t.Context(), name, []byte(value))
	if err != nil {
		t.Fatalf("Create(%q): %v", name, err)
	}
	cleanup(t, s, name, opts)
	return info
}

// mustGet reads a secret's current version.
func mustGet(t *testing.T, s secrets.Store, name string) secrets.Secret {
	t.Helper()
	secret, err := s.Get(t.Context(), name)
	if err != nil {
		t.Fatalf("Get(%q): %v", name, err)
	}
	return secret
}

// mustArchive archives a secret.
func mustArchive(t *testing.T, s secrets.Store, name string) {
	t.Helper()
	if err := secrets.Archive(t.Context(), s, name); err != nil {
		t.Fatalf("Archive(%q): %v", name, err)
	}
}

// mustList lists the secrets with prefix.
func mustList(t *testing.T, s secrets.Store, prefix string) []secrets.Entry {
	t.Helper()
	entries, err := s.List(t.Context(), prefix)
	if err != nil {
		t.Fatalf("List(%q): %v", prefix, err)
	}
	return entries
}

// names returns the names of entries.
func names(entries []secrets.Entry) []string {
	var names []string
	for _, e := range entries {
		names = append(names, e.Name)
	}
	return names
}

// cleanup destroys name when the test ends, archiving it first if the store
// needs that. A secret that's already gone is fine. It can't use
// t.Context, which is canceled before cleanups run.
func cleanup(t *testing.T, s secrets.Store, name string, opts Options) {
	t.Cleanup(func() {
		ctx := context.Background()
		if opts.DestroyArchivedOnly {
			if err := secrets.Archive(ctx, s, name); err != nil && !errors.Is(err, secrets.ErrNotFound) {
				t.Errorf("archiving %s: %v", name, err)
			}
		}
		if err := s.Destroy(ctx, name); err != nil && !errors.Is(err, secrets.ErrNotFound) {
			t.Errorf("destroying %s: %v", name, err)
		}
	})
}
