// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package azurekeyvault_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/security/keyvault/azsecrets"
)

// fakeVault is a Key Vault secrets API whose deletes, recoveries and purges
// finish a few requests late, as the real service's do, which Floci can't
// be made to do.
type fakeVault struct {
	mu sync.Mutex
	// url is the server's URL, which secret IDs start with.
	url string
	// lag is how many requests about a secret still see a delete, recovery
	// or purge running.
	lag int
	// active and deleted hold each secret's versions, oldest first, by Key
	// Vault name.
	active, deleted map[string][]fakeVersion
	// running holds deletes, recoveries and purges that haven't finished.
	running map[string]*fakeOperation
	// managed holds names of secrets that back certificates.
	managed map[string]bool
	// versions counts versions written, to make their IDs.
	versions int
	// conflicts counts writes refused because a delete or purge was
	// running.
	conflicts int
	// requests counts requests with authorization.
	requests int
	// beforeSet runs before each write, under mu, such as to archive the
	// secret behind the Store's back.
	beforeSet func(f *fakeVault, name string)
}

// fakeVersion is one version of a secret.
type fakeVersion struct {
	id, value string
}

// fakeOperation is a delete, recovery or purge that's still running.
type fakeOperation struct {
	// kind is "delete", "recover" or "purge".
	kind string
	// versions are the secret's versions, which it moves.
	versions []fakeVersion
	// left is how many more requests see it running.
	left int
}

// newFakeVault starts a fakeVault and returns a client for it.
func newFakeVault(t *testing.T, lag int) (*fakeVault, *azsecrets.Client) {
	t.Helper()
	f := &fakeVault{
		lag:     lag,
		active:  map[string][]fakeVersion{},
		deleted: map[string][]fakeVersion{},
		running: map[string]*fakeOperation{},
		managed: map[string]bool{},
	}
	server := httptest.NewTLSServer(f)
	t.Cleanup(server.Close)
	f.url = server.URL
	client, err := azsecrets.NewClient(server.URL, fakeCredential{}, &azsecrets.ClientOptions{
		ClientOptions:                        azcore.ClientOptions{Transport: server.Client()},
		DisableChallengeResourceVerification: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return f, client
}

// fakeCredential is an Azure credential with a token nothing checks.
type fakeCredential struct{}

// GetToken returns a token that expires in an hour.
func (fakeCredential) GetToken(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
	return azcore.AccessToken{Token: "fake", ExpiresOn: time.Now().Add(time.Hour)}, nil
}

// ServeHTTP answers a request for /secrets or /deletedsecrets.
func (f *fakeVault) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") == "" {
		// Key Vault clients send a first request without a token, to learn
		// which one to ask for.
		w.Header().Set("WWW-Authenticate", `Bearer authorization="https://login.microsoftonline.com/tenant" resource="https://vault.azure.net"`)
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests++
	path := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	collection, name, version := path[0], "", ""
	if len(path) > 1 {
		name = path[1]
		f.tick(name)
	}
	if len(path) > 2 {
		version = path[2]
	}
	switch {
	case name == "" && r.Method == http.MethodGet:
		f.list(w, collection)
	case collection == "secrets" && r.Method == http.MethodGet:
		f.get(w, name, version)
	case collection == "secrets" && r.Method == http.MethodPut:
		f.set(w, r, name)
	case collection == "secrets" && r.Method == http.MethodDelete:
		f.start(w, "delete", name, f.active)
	case collection == "deletedsecrets" && version == "recover":
		f.start(w, "recover", name, f.deleted)
	case collection == "deletedsecrets" && r.Method == http.MethodDelete:
		f.start(w, "purge", name, f.deleted)
	case collection == "deletedsecrets" && r.Method == http.MethodGet:
		if _, ok := f.deleted[name]; !ok {
			fail(w, http.StatusNotFound, "SecretNotFound", "")
			return
		}
		reply(w, f.deletedSecret(name))
	default:
		fail(w, http.StatusBadRequest, "BadParameter", "")
	}
}

// locked calls fn with f locked, and returns its result.
func (f *fakeVault) locked(fn func() bool) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return fn()
}

// requestCount returns how many requests with authorization f has served.
func (f *fakeVault) requestCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests
}

// tick counts a request against a secret's running operation, finishing it
// once its lag is used up.
func (f *fakeVault) tick(name string) {
	op, ok := f.running[name]
	if !ok {
		return
	}
	if op.left > 0 {
		op.left--
		return
	}
	delete(f.running, name)
	switch op.kind {
	case "delete":
		f.deleted[name] = op.versions
	case "recover":
		f.active[name] = op.versions
	}
}

// get answers a read of a secret's version, or its latest if version is
// empty. Deleted secrets read as missing, as in Key Vault.
func (f *fakeVault) get(w http.ResponseWriter, name, version string) {
	versions := f.active[name]
	for i := len(versions) - 1; i >= 0; i-- {
		if v := versions[i]; version == "" || v.id == version {
			reply(w, f.secret(name, v))
			return
		}
	}
	fail(w, http.StatusNotFound, "SecretNotFound", "")
}

// set answers a write, refusing a secret that's deleted or being deleted.
func (f *fakeVault) set(w http.ResponseWriter, r *http.Request, name string) {
	if f.beforeSet != nil {
		f.beforeSet(f, name)
	}
	if op, ok := f.running[name]; ok && op.kind != "recover" {
		f.conflicts++
		fail(w, http.StatusConflict, "Conflict", "ObjectIsBeingDeleted")
		return
	}
	if _, ok := f.deleted[name]; ok {
		fail(w, http.StatusConflict, "Conflict", "ObjectIsDeletedButRecoverable")
		return
	}
	var body struct{ Value string }
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		fail(w, http.StatusBadRequest, "BadParameter", "")
		return
	}
	f.versions++
	v := fakeVersion{id: fmt.Sprintf("%032x", f.versions), value: body.Value}
	f.active[name] = append(f.active[name], v)
	reply(w, f.secret(name, v))
}

// start begins a delete, recovery or purge of a secret in from, which
// finishes after f.lag more requests about it.
func (f *fakeVault) start(w http.ResponseWriter, kind, name string, from map[string][]fakeVersion) {
	versions, ok := from[name]
	if !ok {
		fail(w, http.StatusNotFound, "SecretNotFound", "")
		return
	}
	delete(from, name)
	f.running[name] = &fakeOperation{kind: kind, versions: versions, left: f.lag}
	if kind == "purge" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	reply(w, f.secret(name, versions[len(versions)-1]))
}

// list answers a listing of active or deleted secrets, in one page.
func (f *fakeVault) list(w http.ResponseWriter, collection string) {
	items := []map[string]any{}
	if collection == "secrets" {
		for name := range f.active {
			items = append(items, map[string]any{"id": f.url + "/secrets/" + name, "managed": f.managed[name]})
		}
	} else {
		for name := range f.deleted {
			items = append(items, f.deletedSecret(name))
		}
	}
	reply(w, map[string]any{"value": items})
}

// secret returns a secret's JSON form at version v.
func (f *fakeVault) secret(name string, v fakeVersion) map[string]any {
	return map[string]any{"id": f.url + "/secrets/" + name + "/" + v.id, "value": v.value}
}

// deletedSecret returns a deleted secret's JSON form, purged in 7 days.
func (f *fakeVault) deletedSecret(name string) map[string]any {
	return map[string]any{
		"id":                 f.url + "/secrets/" + name,
		"recoveryId":         f.url + "/deletedsecrets/" + name,
		"scheduledPurgeDate": time.Now().Add(7 * 24 * time.Hour).Unix(),
	}
}

// reply writes v as a JSON response.
func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// fail writes a Key Vault error response, with inner as its inner error
// code if it isn't empty.
func fail(w http.ResponseWriter, status int, code, inner string) {
	body := map[string]any{"code": code, "message": code}
	if inner != "" {
		body["innererror"] = map[string]string{"code": inner}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": body})
}
