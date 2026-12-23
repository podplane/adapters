// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package awssecretsmanager_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"

	"github.com/podplane/adapters/secrets"
	"github.com/podplane/adapters/secrets/awssecretsmanager"
)

// secretClient records which resource each lifecycle request addresses.
type secretClient struct {
	t          *testing.T
	id, region string
	calls      []string
}

// Do simulates a scheduled deletion so Restore must make both requests.
func (c *secretClient) Do(r *http.Request) (*http.Response, error) {
	var input struct{ SecretId, VersionId, NextToken string }
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		return nil, err
	}
	_, op, _ := strings.Cut(r.Header.Get("X-Amz-Target"), ".")
	if (op != "ListSecrets" && input.SecretId != c.id) || r.URL.Host != "secretsmanager."+c.region+".amazonaws.com" {
		c.t.Errorf("target %q at %q, want %q in %s", input.SecretId, r.URL.Host, c.id, c.region)
	}
	c.calls = append(c.calls, op+input.VersionId)
	if op == "ListSecrets" {
		body := `{"NextToken":"more","SecretList":[{"Name":"db-old","ARN":"arn:aws:secretsmanager:eu-west-1:123456789012:secret:db-old-abcdef","DeletedDate":1700000000}]}`
		if input.NextToken != "" {
			body = `{"SecretList":[{"Name":"db","ARN":"arn:aws:secretsmanager:eu-west-1:123456789012:secret:db-AbCd01"},{"Name":"DB","ARN":"arn:aws:secretsmanager:eu-west-1:123456789012:secret:DB-abcdef"}]}`
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"DeletedDate":1700000000,"SecretString":"abc"}`))}, nil
}

// TestListReferences checks full ARNs survive pagination, filtering and reuse.
func TestListReferences(t *testing.T) {
	const base = "arn:aws:secretsmanager:eu-west-1:123456789012:secret:"
	c := &secretClient{t: t, id: base + "db-AbCd01", region: "eu-west-1"}
	s := awssecretsmanager.NewFromClient(secretsmanager.New(secretsmanager.Options{Region: "us-east-1", Credentials: aws.AnonymousCredentials{}, HTTPClient: c}))
	ctx := t.Context()
	entries, err := s.List(ctx, base+"db-")
	if err != nil || len(entries) != 2 || entries[0].Name != c.id || entries[1].Name != base+"db-old-abcdef" || entries[1].Status != secrets.StatusArchived {
		t.Fatalf("List: %v, %v", entries, err)
	}
	if _, err := s.Get(ctx, entries[0].Name); err != nil {
		t.Fatal(err)
	}
	if got, err := s.List(ctx, strings.Replace(base, "123456789012", "111111111111", 1)); err != nil || len(got) != 0 {
		t.Fatalf("other account: %v, %v", got, err)
	}
	if _, err := s.List(ctx, base+"db:3"); !errors.Is(err, secrets.ErrInvalidName) {
		t.Fatalf("versioned prefix: %v", err)
	}
	c.region = "us-east-1"
	if got, err := s.List(ctx, "db-"); err != nil || len(got) != 1 || got[0].Name != "db-old" {
		t.Fatalf("plain prefix: %v, %v", got, err)
	}
}

// TestSecretARN checks every operation on an existing secret preserves the
// complete ARN, including the suffix AWS uses to distinguish recreated secrets.
func TestSecretARN(t *testing.T) {
	const arn = "arn:aws:secretsmanager:eu-west-1:123456789012:secret:/prod/key-AbCd01"
	const version = "0123456789abcdef0123456789abcdef"
	c := &secretClient{t: t, id: arn, region: "eu-west-1"}
	s := awssecretsmanager.NewFromClient(secretsmanager.New(secretsmanager.Options{Region: "us-east-1", Credentials: aws.AnonymousCredentials{}, HTTPClient: c}))
	ctx := t.Context()
	if _, err := s.Create(ctx, arn, []byte("x")); !errors.Is(err, secrets.ErrInvalidName) {
		t.Errorf("Create accepted ARN: %v", err)
	}
	for _, bad := range []string{strings.TrimSuffix(arn, "-AbCd01"), arn + ":3", strings.Replace(arn, "secretsmanager", "ssm", 1)} {
		if err := s.Destroy(ctx, bad); !errors.Is(err, secrets.ErrInvalidName) {
			t.Errorf("Destroy accepted %q: %v", bad, err)
		}
	}
	if got, err := s.Get(ctx, arn); err != nil || got.Name != arn || string(got.Value) != "abc" {
		t.Fatalf("Get: %v, %v", got, err)
	}
	if got, err := s.GetVersion(ctx, arn, version); err != nil || got.Name != arn {
		t.Fatalf("GetVersion: %v, %v", got, err)
	}
	if got, err := s.Update(ctx, arn, []byte("new")); err != nil || got.Name != arn {
		t.Fatalf("Update: %v, %v", got, err)
	}
	for _, op := range []func(context.Context, string) error{s.Archive, s.Restore, s.Destroy} {
		if err := op(ctx, arn); err != nil {
			t.Fatal(err)
		}
	}
	c.id, c.region = "plain", "us-east-1"
	if _, err := s.Get(ctx, "plain"); err != nil {
		t.Fatal(err)
	}
	want := []string{"GetSecretValue", "GetSecretValue" + version, "PutSecretValue", "DeleteSecret", "DescribeSecret", "RestoreSecret", "DeleteSecret", "GetSecretValue"}
	if !slices.Equal(c.calls, want) {
		t.Fatalf("requests %v, want %v", c.calls, want)
	}
}
