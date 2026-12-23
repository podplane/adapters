// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package awsparameterstore_test

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssm"

	"github.com/podplane/adapters/secrets"
	"github.com/podplane/adapters/secrets/awsparameterstore"
)

// parameterClient records the requests the SDK would send to AWS.
type parameterClient struct {
	host, selector string
	decrypt        bool
	calls          int
}

// Do returns the resolved version even for a label.
func (c *parameterClient) Do(r *http.Request) (*http.Response, error) {
	c.calls++
	var input struct {
		Name           string
		WithDecryption bool
		Shared         bool
	}
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		return nil, err
	}
	c.host, c.selector, c.decrypt = r.URL.Host, input.Name, input.WithDecryption
	if strings.HasSuffix(r.Header.Get("X-Amz-Target"), ".DescribeParameters") {
		body := `{"Parameters":[{"Name":"/prod/key","ARN":"arn:aws:ssm:eu-west-1:111111111111:parameter/prod/key"}]}`
		if input.Shared {
			body = `{"Parameters":[{"Name":"/prod/key","ARN":"arn:aws:ssm:eu-west-1:222222222222:parameter/prod/key"},{"Name":"/dev/key","ARN":"arn:aws:ssm:eu-west-1:222222222222:parameter/dev/key"}]}`
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"Parameter":{"Value":"abc","Version":7}}`))}, nil
}

// TestListReferences distinguishes identical paths owned by different accounts.
func TestListReferences(t *testing.T) {
	const local = "arn:aws:ssm:eu-west-1:111111111111:parameter/"
	const shared = "arn:aws:ssm:eu-west-1:222222222222:parameter/"
	c := new(parameterClient)
	s := awsparameterstore.NewFromClient(ssm.New(ssm.Options{Region: "us-east-1", Credentials: aws.AnonymousCredentials{}, HTTPClient: c}))
	for _, tc := range []struct {
		prefix, want, region string
		calls                int
	}{
		{local, local + "prod/key", "eu-west-1", 1},
		{shared + "prod/", shared + "prod/key", "eu-west-1", 2},
		{"/prod/", "/prod/key", "us-east-1", 1},
	} {
		c.calls = 0
		entries, err := s.List(t.Context(), tc.prefix)
		if err != nil || len(entries) != 1 || entries[0].Name != tc.want || c.calls != tc.calls || c.host != "ssm."+tc.region+".amazonaws.com" {
			t.Fatalf("List(%q): %v, %v, requests %+v", tc.prefix, entries, err, c)
		}
		if _, err := s.Get(t.Context(), entries[0].Name); err != nil || c.selector != tc.want {
			t.Fatalf("Get: %v, selector %q", err, c.selector)
		}
	}
	if _, err := s.List(t.Context(), shared+"prod/key:2"); !errors.Is(err, secrets.ErrInvalidName) {
		t.Fatalf("versioned prefix: %v", err)
	}
}

// TestParameterReferences checks that labels and version numbers are sent
// separately from the ARN's own colons, without changing the default region.
func TestParameterReferences(t *testing.T) {
	const arn = "arn:aws:ssm:eu-west-1:123456789012:parameter/prod/key"
	c := new(parameterClient)
	s := awsparameterstore.NewFromClient(ssm.New(ssm.Options{Region: "us-east-1", Credentials: aws.AnonymousCredentials{}, HTTPClient: c}))
	for _, tc := range []struct{ ref, name, version, region string }{
		{arn, arn, "", "eu-west-1"},
		{arn + ":production", arn, "production", "eu-west-1"},
		{arn + ":7", arn, "7", "eu-west-1"},
		{"/prod/key:blue", "/prod/key", "blue", "us-east-1"},
		{"arn:blue", "arn", "blue", "us-east-1"},
		{"key", "key", "", "us-east-1"},
	} {
		name, version, err := awsparameterstore.SplitReference(tc.ref)
		if err != nil || name != tc.name || version != tc.version {
			t.Fatalf("SplitReference(%q) = %q, %q, %v", tc.ref, name, version, err)
		}
		var got secrets.Secret
		if version == "" {
			got, err = s.Get(t.Context(), name)
		} else {
			got, err = s.GetVersion(t.Context(), name, version)
		}
		if err != nil || got.Name != name || got.Version != "7" || string(got.Value) != "abc" || c.selector != tc.ref || !c.decrypt || c.host != "ssm."+tc.region+".amazonaws.com" {
			t.Fatalf("read %q: %v, %v, request %+v", tc.ref, got, err, c)
		}
	}
	c.calls = 0
	for _, ref := range []string{arn + ":", arn + ":v:2", "key:0", "key:SSMtest", "key:1abc", "arn:aws:ssm:eu-west-1:123:parameter/key"} {
		if _, _, err := awsparameterstore.SplitReference(ref); !errors.Is(err, secrets.ErrInvalidName) {
			t.Errorf("accepted invalid reference %q: %v", ref, err)
		}
	}
	_, get := s.Get(t.Context(), arn+":7")
	_, create := s.Create(t.Context(), arn, []byte("new"))
	_, update := s.Update(t.Context(), arn, []byte("new"))
	for _, err := range []error{get, create, update, s.Destroy(t.Context(), arn)} {
		if !errors.Is(err, secrets.ErrInvalidName) {
			t.Errorf("want invalid name, got %v", err)
		}
	}
	if c.calls != 0 {
		t.Fatalf("invalid references made %d requests", c.calls)
	}
}
