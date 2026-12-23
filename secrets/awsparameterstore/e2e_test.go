// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package awsparameterstore_test

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssm"

	"github.com/podplane/adapters/internal/e2e"
	"github.com/podplane/adapters/secrets"
	"github.com/podplane/adapters/secrets/awsparameterstore"
	"github.com/podplane/adapters/secrets/secretstest"
)

// TestFloci runs the secrets conformance tests against Floci's AWS
// emulator.
func TestFloci(t *testing.T) {
	e2e.Require(t)
	endpoint := e2e.FlociAWS(t)
	s, err := awsparameterstore.New(t.Context(), awsparameterstore.Config{Endpoint: endpoint})
	if err != nil {
		t.Fatal(err)
	}
	secretstest.Run(t, s, awsparameterstore.PortableNames, secretstest.Options{Base64Binary: true})
	t.Run("EmptyValue", func(t *testing.T) {
		if _, err := s.Create(t.Context(), "empty", nil); !errors.Is(err, secrets.ErrInvalidValue) {
			t.Errorf("creating an empty text value returned %v, want ErrInvalidValue", err)
		}
		if _, err := s.Create(t.Context(), "empty", nil, secrets.Binary()); !errors.Is(err, secrets.ErrInvalidValue) {
			t.Errorf("creating an empty binary value returned %v, want ErrInvalidValue", err)
		}
	})
	t.Run("MalformedVersion", func(t *testing.T) {
		for _, version := range []string{"", "0", "1:2", "1label", "aws-test", "SSM-x"} {
			if _, err := s.GetVersion(t.Context(), "anything", version); !errors.Is(err, secrets.ErrNotFound) {
				t.Errorf("GetVersion(%q) returned %v, want ErrNotFound", version, err)
			}
		}
	})
}

// TestPortableNames checks secret names map to the parameter names the
// Podplane operator gives them, which Parameter Store accepts.
func TestPortableNames(t *testing.T) {
	t.Parallel()
	if got, err := awsparameterstore.PortableNames.ProviderName("prod/payments/api-key"); err != nil || got != "/prod/payments/api-key" {
		t.Errorf("ProviderName returned %q, %v, want /prod/payments/api-key", got, err)
	}
}

// TestNames checks names Parameter Store would reject fail before any
// request, and that names at its limits reach it.
func TestNames(t *testing.T) {
	t.Parallel()
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		w.Header().Set("X-Amzn-ErrorType", "ParameterNotFound")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"__type":"ParameterNotFound","message":"not found"}`)
	}))
	t.Cleanup(server.Close)
	s := awsparameterstore.NewFromClient(ssm.New(ssm.Options{
		Region:       "us-east-1",
		BaseEndpoint: aws.String(server.URL),
		Credentials:  aws.AnonymousCredentials{},
	}))

	levels := func(n int) string { return strings.Repeat("/l", n) }
	long := "/" + strings.Repeat("a", 974) // With the shortest ARN, 1011 characters.
	for _, name := range []string{"", "a/b", "/a b", "/aws/x", "SSM-x", "/a:1", "/a//b", "/a/", "/", levels(16), long + "a"} {
		if _, err := s.Get(t.Context(), name); !errors.Is(err, secrets.ErrInvalidName) {
			t.Errorf("Get(%q) returned %v, want ErrInvalidName", name, err)
		}
	}
	if requests != 0 {
		t.Errorf("rejecting invalid names made %d requests, want none", requests)
	}
	for _, name := range []string{"plain", "/a.b_c-d", "/x/aws", levels(15), long} {
		if _, err := s.Get(t.Context(), name); !errors.Is(err, secrets.ErrNotFound) {
			t.Errorf("Get(%q) returned %v, want ErrNotFound from Parameter Store", name, err)
		}
	}
}

// TestAWS runs the secrets conformance tests against Parameter Store in the
// account and region the SDK's defaults choose, when
// ADAPTERS_E2E_AWS_PARAMETER_STORE=1.
func TestAWS(t *testing.T) {
	e2e.Require(t)
	if os.Getenv("ADAPTERS_E2E_AWS_PARAMETER_STORE") != "1" {
		t.Skip("set ADAPTERS_E2E_AWS_PARAMETER_STORE=1 to run against AWS Parameter Store")
	}
	s, err := awsparameterstore.New(t.Context(), awsparameterstore.Config{})
	if err != nil {
		t.Fatal(err)
	}
	secretstest.Run(t, s, awsparameterstore.PortableNames, secretstest.Options{Base64Binary: true})
}
