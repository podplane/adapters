// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package awsparameterstore_test

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/aws/aws-sdk-go-v2/service/ssm/types"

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
	secretstest.Run(t, s, secretstest.Options{Base64Binary: true})
	t.Run("EmptyValue", func(t *testing.T) {
		for _, opts := range []secrets.WriteOptions{{}, {Binary: true}} {
			if _, err := s.Create(t.Context(), "empty", nil, opts); !errors.Is(err, secrets.ErrInvalidValue) {
				t.Errorf("creating an empty value with %+v returned %v, want ErrInvalidValue", opts, err)
			}
		}
	})
	t.Run("MalformedVersion", func(t *testing.T) {
		for _, version := range []string{"", "0", "-1", "one", "1:2"} {
			if _, err := s.GetVersion(t.Context(), "anything", version); !errors.Is(err, secrets.ErrNotFound) {
				t.Errorf("GetVersion(%q) returned %v, want ErrNotFound", version, err)
			}
		}
	})
	t.Run("BackendNames", func(t *testing.T) {
		cfg, err := config.LoadDefaultConfig(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		client := ssm.NewFromConfig(cfg, func(o *ssm.Options) { o.BaseEndpoint = aws.String(endpoint) })
		testBackendNames(t, s, client)
	})
}

// testBackendNames checks secrets get the parameter names the Podplane
// operator gives them, and that List skips parameters whose names aren't
// valid.
func testBackendNames(t *testing.T, s *awsparameterstore.Store, client *ssm.Client) {
	const name = "backend-names/platform/binding/api-key"
	if _, err := s.Create(t.Context(), name, []byte("v"), secrets.WriteOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Destroy(context.Background(), name) })
	out, err := client.GetParameter(t.Context(), &ssm.GetParameterInput{Name: aws.String("/" + name), WithDecryption: aws.Bool(true)})
	if err != nil || aws.ToString(out.Parameter.Value) != "v" {
		t.Errorf("reading /%s directly returned %v, want the value Create wrote", name, err)
	}

	const foreign = "/backend-names/Other_Tool"
	if _, err := client.PutParameter(t.Context(), &ssm.PutParameterInput{Name: aws.String(foreign), Value: aws.String("x"), Type: types.ParameterTypeString}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = client.DeleteParameter(context.Background(), &ssm.DeleteParameterInput{Name: aws.String(foreign)})
	})
	want := []secrets.Entry{{Name: name, Status: secrets.StatusActive}}
	if got, err := s.List(t.Context(), "backend-names/"); err != nil || !slices.Equal(got, want) {
		t.Errorf("List returned %v, %v, want only %q", got, err, name)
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
	secretstest.Run(t, s, secretstest.Options{Base64Binary: true})
}
