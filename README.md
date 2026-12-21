# Podplane Provider Adapters

This repository contains the shared Go modules for the object storage and
secrets providers Podplane supports, used across Podplane and its subprojects.

Podplane is an open source Kubernetes distribution & PaaS created by [Nadrama](https://nadrama.com/).

Each provider is an adapter: a Go package that implements one small interface,
`storage.Bucket` or `secrets.Store`, on top of the provider's own SDK or API.
Code written against the interface works with any provider, and every adapter
passes the same conformance tests.

## Providers

The slugs are the ones in Podplane's provider specification, as used in
configuration. Each adapter's package name is its slug without hyphens.

| Category | Slug | Package | Import path |
| --- | --- | --- | --- |
| Object Storage | `aws-s3` | `awss3` | `github.com/podplane/adapters/storage/awss3` |
| Object Storage | `google-cloud-storage` | `googlecloudstorage` | `github.com/podplane/adapters/storage/googlecloudstorage` |
| Object Storage | `filesystem` | `filesystem` | `github.com/podplane/adapters/storage/filesystem` |
| Secrets | `aws-secrets-manager` | `awssecretsmanager` | `github.com/podplane/adapters/secrets/awssecretsmanager` |
| Secrets | `aws-parameter-store` | `awsparameterstore` | `github.com/podplane/adapters/secrets/awsparameterstore` |
| Secrets | `google-secret-manager` | `googlesecretmanager` | `github.com/podplane/adapters/secrets/googlesecretmanager` |
| Secrets | `openbao` | `openbao` | `github.com/podplane/adapters/secrets/openbao` |
| Secrets | `vault` | `vault` | `github.com/podplane/adapters/secrets/vault` |

`aws-s3` also works with S3-compatible stores. SeaweedFS is tested - just set
`Endpoint` and `PathStyle` in its `Config`.

Every adapter is its own package. Adapters that need a provider SDK are also
their own Go modules, so a program only downloads and builds the SDKs of the
providers it imports. The others, `storage/filesystem`, `secrets/openbao` and
`secrets/vault`, need only the standard library, so they live in the core
module, `github.com/podplane/adapters`, with the `storage` and `secrets`
interfaces, the in-memory implementations for tests, and the conformance
tests. The core module uses only the standard library.

## Usage

Import the core module and the adapters you need:

```console
go get github.com/podplane/adapters github.com/podplane/adapters/storage/awss3
```

Create a bucket or store with the adapter's `New`, which configures a client
from a `Config`, or `NewFromClient`, which takes a client you've configured
yourself. Credentials come from each provider's usual environment, such as the
AWS SDK's default chain or Google's Application Default Credentials, and are
never read from `Config`.

```go
b, err := awss3.New(ctx, awss3.Config{Bucket: "my-bucket"})
if err != nil {
	return err
}

// Write only if nobody else has since we read the object.
data, info, err := storage.ReadAll(ctx, b, "state.json")
if err != nil {
	return err
}
_, err = storage.PutBytes(ctx, b, "state.json", update(data), storage.PutOptions{IfMatch: info.Version})
if errors.Is(err, storage.ErrPreconditionFailed) {
	// Someone else wrote it first: read it again and retry.
}
```

Code that coordinates through conditional writes, such as leader election,
should check at startup that the bucket enforces them, because some
S3-compatible stores accept the conditions and ignore them:

```go
if err := storage.CheckConditionalWrites(ctx, b, ".adapters-probe"); err != nil {
	return err
}
```

A missing bucket fails every write and `List` with `storage.ErrBucketNotFound`,
but some providers report it as a missing object on `Head`, `Get` or `Delete`.
A program that only reads, such as a registry, should list one object at
startup, so a misconfigured bucket name fails then rather than looking empty:

```go
if _, err := b.List(ctx, storage.ListOptions{Limit: 1}); err != nil {
	return err
}
```

Server-side copy and batch deletes aren't available on every provider. Use
`storage.Copy` and `storage.DeleteBatch`, which use the provider's own support
where it exists and fall back to `Get`, `Put` and `Delete` where it doesn't.
`storage.Supports` reports which a bucket has.

`Put` streams its body. Pass -1 as the size when you don't know it, such as for
a network stream, and the adapter uses a multipart or resumable upload if the
body turns out to need one. Objects can carry custom metadata in
`PutOptions.Metadata`, limited by `storage.ValidateMetadata` to lowercase keys
and ASCII values that every provider returns unchanged. `Head` reports it, but
`Get` and `List` don't. `storage.WithPrefix` keeps a caller's objects under a
key prefix, such as one per tenant, and `storage.ETag` turns a version into an
HTTP entity tag that every adapter accepts back.

Secret names are the same on every provider: paths of lowercase segments,
such as `prod-cluster/payments/api/db-password`, following the rules in
`secrets.ValidateName`. Each adapter maps them to its provider's form, the
same way the Podplane operator does: `/prod-cluster/payments/api/db-password`
on AWS, and `prod-cluster_payments_api_db-password` on Google Secret Manager.
Invalid names are rejected, never converted.

Secrets follow the Podplane operator's lifecycle. `Create` makes a new secret
and `Update` adds a version to an existing one. Both refuse an archived secret.
Archiving makes a secret unreadable until it's restored, and `Destroy` removes
it for good. Every provider except Parameter Store can archive. Use
`secrets.Archive` and `secrets.Restore`, which return
`secrets.ErrArchiveUnsupported` and `secrets.ErrRestoreUnsupported` where the
provider can't, or check first with `secrets.Supports`:

```go
if err := secrets.Archive(ctx, s, "prod-cluster/payments/api/db-password"); errors.Is(err, secrets.ErrArchiveUnsupported) {
	// Parameter Store: only Destroy removes a secret.
}
```

Values are UTF-8 text unless written with `WriteOptions{Binary: true}`. Parameter
Store, OpenBao and Vault only hold text, so they store binary values as padded
standard base64, and `Get` returns that text, as the Podplane operator's CSI
mounts do.

Programs that choose a provider from configuration switch on its slug and
import every adapter they support:

```go
func openBucket(ctx context.Context, cfg Config) (storage.Bucket, error) {
	switch cfg.Provider {
	case storage.AWSS3: // "aws-s3"
		b, err := awss3.New(ctx, cfg.AWSS3)
		if err != nil {
			return nil, err
		}
		return b, nil
	case storage.GoogleCloudStorage: // "google-cloud-storage"
		b, err := googlecloudstorage.New(ctx, cfg.GoogleCloudStorage)
		if err != nil {
			return nil, err
		}
		return b, nil
	case storage.Filesystem: // "filesystem"
		b, err := filesystem.New(cfg.Filesystem)
		if err != nil {
			return nil, err
		}
		return b, nil
	}
	return nil, fmt.Errorf("unsupported object storage provider %q", cfg.Provider)
}
```

## Development

The development tools are pinned: Go tools in `tools/go.mod`, and others, such
as SeaweedFS and OpenBao for the end-to-end tests, in `mise.toml`. Install them
with:

```console
make setup
```

Run `make` to see every target. The main ones are:

- `make test` runs every module's unit tests.
- `make e2e` also runs each adapter's conformance tests against a real server:
  SeaweedFS for `awss3`, OpenBao for `openbao` and `vault`, and the
  [Floci](https://floci.io/) AWS and Google Cloud emulators for the other
  adapters. Floci runs in a container, so it needs Docker or Podman.
- `make lint` and `make precommit` run the linters and the pre-commit checks.

The end-to-end tests can also run against the real providers. Each is skipped
unless its variable is set, and uses the provider's usual credentials:

| Variable | Runs |
| --- | --- |
| `ADAPTERS_E2E_AWS_S3_BUCKET` | `awss3` against that bucket |
| `ADAPTERS_E2E_GOOGLE_BUCKET` | `googlecloudstorage` against that bucket |
| `ADAPTERS_E2E_AWS_SECRETS_MANAGER=1` | `awssecretsmanager` in the default account and region |
| `ADAPTERS_E2E_AWS_PARAMETER_STORE=1` | `awsparameterstore` in the default account and region |
| `ADAPTERS_E2E_GOOGLE_PROJECT` | `googlesecretmanager` in that project |

The storage tests leave objects under `storagetest/` for a lifecycle rule to
expire. The secrets tests delete the secrets they create.

## Releases

Every module is released together at the same version, following semantic
versioning. Each provider module requires the core module at the version it's
released with, and a `replace` directive keeps development on the local copy.

To release `vX.Y.Z`, run `make tag VERSION=vX.Y.Z` on an up-to-date `main`.
If any provider module doesn't require the core module at `vX.Y.Z` yet, it
asks, then commits that change to `main` as "Release vX.Y.Z", signed and signed
off. It then tags the core module `vX.Y.Z` and each provider module with its
directory as a prefix, such as `storage/awss3/vX.Y.Z`, and prints the push
command:

```console
git push --atomic origin main vX.Y.Z storage/awss3/vX.Y.Z ...
```

`--atomic` pushes `main` and every tag, or none of them, so the tags can't
land without their commit. Running `make tag` again changes nothing. In CI,
where `CI` is set, it commits without asking.

The pre-push hook that `make setup` installs refuses to push a release whose
tagged commit isn't on `main` and isn't going there in the same push, whose
provider modules require another core version, or that leaves out a module's
tag, or has one on another commit.

## License

Podplane is licensed under the Apache License, Version 2.0.
Copyright The Podplane Authors.

See the [LICENSE](./LICENSE) file for details.
