# Podplane Provider Adapters

Go modules for the object storage, secrets, and coordination providers that
Podplane supports, used across Podplane and its subprojects.

Podplane is an open source Kubernetes distribution & PaaS created by [Nadrama](https://nadrama.com/).

Each provider is an adapter: a Go package that implements one small interface,
`storage.Bucket`, `secrets.Store`, or `coordination.Store`, on top of the
provider's own SDK or API. Code written against the interface works with any
provider, and every adapter passes the same conformance tests.

## Providers

| Category | Slug | Import path |
| --- | --- | --- |
| [Object storage](docs/storage.md) | `aws-s3` | `github.com/podplane/adapters/storage/awss3` |
| | `google-cloud-storage` | `github.com/podplane/adapters/storage/googlecloudstorage` |
| | `filesystem` | `github.com/podplane/adapters/storage/filesystem` |
| [Secrets](docs/secrets.md) | `aws-secrets-manager` | `github.com/podplane/adapters/secrets/awssecretsmanager` |
| | `aws-parameter-store` | `github.com/podplane/adapters/secrets/awsparameterstore` |
| | `google-secret-manager` | `github.com/podplane/adapters/secrets/googlesecretmanager` |
| | `azure-key-vault` | `github.com/podplane/adapters/secrets/azurekeyvault` |
| | `openbao` | `github.com/podplane/adapters/secrets/openbao` |
| | `vault` | `github.com/podplane/adapters/secrets/vault` |
| [Coordination](docs/coordination.md) | `aws-dynamodb` | `github.com/podplane/adapters/coordination/awsdynamodb` |
| | `google-firestore` | `github.com/podplane/adapters/coordination/googlefirestore` |

`aws-s3` also works with S3-compatible stores such as SeaweedFS.

Slugs come from Podplane's provider specification and are used in
configuration. Each adapter's package name is its slug without hyphens.



## Usage

The core module, `github.com/podplane/adapters`, holds the interfaces,
in-memory implementations for tests, and the adapters that need only the
standard library. Adapters that need a provider's SDK are their own modules,
so a program only builds the SDKs it imports:

```console
go get github.com/podplane/adapters github.com/podplane/adapters/storage/awss3
```

Create a bucket or store with the adapter's `New`, which configures a client
from a `Config`, or `NewFromClient`, which takes a client you've configured.
Credentials come from each provider's usual environment, such as the AWS SDK's
default chain, Google's Application Default Credentials, or Azure's default
credential chain, never from `Config`.

Programs that choose a provider from configuration switch on its slug:

```go
func openBucket(ctx context.Context, cfg Config) (storage.Bucket, error) {
	var (
		b   storage.Bucket
		err error
	)
	switch cfg.Provider {
	case storage.AWSS3: // "aws-s3"
		b, err = awss3.New(ctx, cfg.AWSS3)
	case storage.GoogleCloudStorage: // "google-cloud-storage"
		b, err = googlecloudstorage.New(ctx, cfg.GoogleCloudStorage)
	case storage.Filesystem: // "filesystem"
		b, err = filesystem.New(cfg.Filesystem)
	default:
		return nil, fmt.Errorf("unsupported object storage provider %q", cfg.Provider)
	}
	if err != nil {
		return nil, err
	}
	return b, nil
}
```

Each category has its own guide: [object storage](docs/storage.md),
[secrets](docs/secrets.md), and [coordination](docs/coordination.md). For
the full API, see the packages on
[pkg.go.dev](https://pkg.go.dev/github.com/podplane/adapters).

## Development

Install the pinned tools and git hooks with `make setup`, then run `make test`
for unit tests, or `make e2e` to also run every adapter against SeaweedFS,
OpenBao, and the Floci emulators, which needs Docker or Podman. See
[development](docs/development.md) for testing against real providers.

## Releases

Every module is released together at the same semantic version. Run
`make tag VERSION=vX.Y.Z` on `main`, then the `git push --atomic` command it
prints. See [releases](docs/development.md#releases) for details.

## License

Podplane is licensed under the Apache License, Version 2.0.
Copyright The Podplane Authors.

See the [LICENSE](./LICENSE) file for details.
