// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package awssecretsmanager_test

import (
	"context"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"

	"github.com/podplane/adapters/internal/e2e"
	"github.com/podplane/adapters/secrets"
	"github.com/podplane/adapters/secrets/awssecretsmanager"
	"github.com/podplane/adapters/secrets/secretstest"
)

// TestFloci runs the secrets conformance tests against Floci's AWS
// emulator.
func TestFloci(t *testing.T) {
	e2e.Require(t)
	endpoint := e2e.FlociAWS(t)
	s, err := awssecretsmanager.New(t.Context(), awssecretsmanager.Config{Endpoint: endpoint})
	if err != nil {
		t.Fatal(err)
	}
	secretstest.Run(t, s, secretstest.Options{})
	t.Run("BackendNames", func(t *testing.T) {
		client := secretsmanager.NewFromConfig(awsConfig(t), func(o *secretsmanager.Options) { o.BaseEndpoint = aws.String(endpoint) })
		testBackendNames(t, s, client)
	})
	t.Run("RestoreUntil", func(t *testing.T) { testRestoreUntil(t, s) })
}

// testRestoreUntil checks List reports when an archived secret stops being
// restorable.
func testRestoreUntil(t *testing.T, s *awssecretsmanager.Store) {
	const name = "restore-until/secret"
	if _, err := s.Create(t.Context(), name, []byte("v"), secrets.WriteOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Destroy(context.Background(), name) })
	if err := s.Archive(t.Context(), name); err != nil {
		t.Fatal(err)
	}
	got, err := s.List(t.Context(), "restore-until/")
	if err != nil || len(got) != 1 || got[0].Status != secrets.StatusArchived || got[0].RestoreUntil.IsZero() {
		t.Fatalf("List returned %v, %v, want %s archived with a restore deadline", got, err, name)
	}
	t.Logf("archived at %v, restorable until %v", time.Now().UTC(), got[0].RestoreUntil.UTC())
}

// testBackendNames checks secrets get the names the Podplane operator gives
// them, and that List skips secrets whose names aren't valid.
func testBackendNames(t *testing.T, s *awssecretsmanager.Store, client *secretsmanager.Client) {
	const name = "backend-names/platform/binding/api-key"
	if _, err := s.Create(t.Context(), name, []byte("v"), secrets.WriteOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Destroy(context.Background(), name) })
	out, err := client.GetSecretValue(t.Context(), &secretsmanager.GetSecretValueInput{SecretId: aws.String("/" + name)})
	if err != nil || aws.ToString(out.SecretString) != "v" {
		t.Errorf("reading /%s directly returned %v, want the value Create wrote", name, err)
	}

	const foreign = "/backend-names/Other_Tool"
	if _, err := client.CreateSecret(t.Context(), &secretsmanager.CreateSecretInput{Name: aws.String(foreign), SecretString: aws.String("x")}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = client.DeleteSecret(context.Background(), &secretsmanager.DeleteSecretInput{SecretId: aws.String(foreign), ForceDeleteWithoutRecovery: aws.Bool(true)})
	})
	want := []secrets.Entry{{Name: name, Status: secrets.StatusActive}}
	if got, err := s.List(t.Context(), "backend-names/"); err != nil || !slices.Equal(got, want) {
		t.Errorf("List returned %v, %v, want only %q", got, err, name)
	}
}

// awsConfig loads the SDK config FlociAWS set up.
func awsConfig(t *testing.T) aws.Config {
	t.Helper()
	cfg, err := config.LoadDefaultConfig(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// TestAWS runs the secrets conformance tests against AWS Secrets Manager in
// the account and region the SDK's defaults choose, when
// ADAPTERS_E2E_AWS_SECRETS_MANAGER=1. The secrets it creates are deleted
// immediately.
func TestAWS(t *testing.T) {
	e2e.Require(t)
	if os.Getenv("ADAPTERS_E2E_AWS_SECRETS_MANAGER") != "1" {
		t.Skip("set ADAPTERS_E2E_AWS_SECRETS_MANAGER=1 to run against AWS Secrets Manager")
	}
	s, err := awssecretsmanager.New(t.Context(), awssecretsmanager.Config{})
	if err != nil {
		t.Fatal(err)
	}
	secretstest.Run(t, s, secretstest.Options{})
}

// TestRecoveryWindow checks New accepts 0 and 7 to 30 days, and nothing else.
func TestRecoveryWindow(t *testing.T) {
	for _, days := range []int{-1, 1, 6, 31} {
		if _, err := awssecretsmanager.New(t.Context(), awssecretsmanager.Config{Region: "us-east-1", RecoveryWindowDays: days}); err == nil {
			t.Errorf("New accepted a recovery window of %d days", days)
		}
	}
	for _, days := range []int{0, 7, 30} {
		if _, err := awssecretsmanager.New(t.Context(), awssecretsmanager.Config{Region: "us-east-1", RecoveryWindowDays: days}); err != nil {
			t.Errorf("New rejected a recovery window of %d days: %v", days, err)
		}
	}
}
