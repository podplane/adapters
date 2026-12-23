# Development

## Tools

The development tools are pinned: Go tools in `tools/go.mod`, and others, such
as SeaweedFS and OpenBao for the end-to-end tests, in `mise.toml`. Install them,
and the git hooks, with:

```console
make setup
```

Run `make` to see every target. The main ones are:

| Target | Runs |
| --- | --- |
| `make test` | Every module's unit tests |
| `make e2e` | Every test, including the end-to-end tests below |
| `make lint` | The linters |
| `make precommit` | The read-only checks the pre-commit hook runs |

`go test ./...` at the root doesn't reach the provider modules, which are their
own Go modules. Use the Make targets, which run in every module.

## End-to-end tests

`make e2e` runs each adapter's conformance tests against a real server:

| Server | Adapters |
| --- | --- |
| SeaweedFS | `awss3`, and `coordination.FromBucket` through it |
| OpenBao | `openbao` and `vault` |
| Floci AWS emulator | `awssecretsmanager`, `awsparameterstore` and `awsdynamodb` |
| Floci Google Cloud emulator | `googlecloudstorage`, `googlesecretmanager` and `googlefirestore` |
| Floci Azure emulator | `azurekeyvault` |

Floci runs in a container, so it needs Docker or Podman.

The tests can also run against the real providers. Each is skipped unless its
variable is set, and uses the provider's usual credentials:

| Variable | Runs |
| --- | --- |
| `ADAPTERS_E2E_AWS_S3_BUCKET` | `awss3` against that bucket |
| `ADAPTERS_E2E_GOOGLE_BUCKET` | `googlecloudstorage` against that bucket |
| `ADAPTERS_E2E_AWS_SECRETS_MANAGER=1` | `awssecretsmanager` in the default account and region |
| `ADAPTERS_E2E_AWS_PARAMETER_STORE=1` | `awsparameterstore` in the default account and region |
| `ADAPTERS_E2E_GOOGLE_PROJECT` | `googlesecretmanager` in that project |
| `ADAPTERS_E2E_AZURE_VAULT_URL` | `azurekeyvault` against that vault, which mustn't have purge protection |
| `ADAPTERS_E2E_AWS_DYNAMODB_TABLE` | `awsdynamodb` against that table |
| `ADAPTERS_E2E_GOOGLE_FIRESTORE_PROJECT` | `googlefirestore` in that project's default database |

The storage tests leave objects under `storagetest/` for a lifecycle rule to
expire. The secrets and coordination tests delete what they create.

## Releases

Every module is released together at the same version, following semantic
versioning. Each provider module requires the core module at the version it's
released with, and a `replace` directive keeps development on the local copy.

To release `vX.Y.Z`, run `make tag VERSION=vX.Y.Z` on an up-to-date `main`. It:

1. Asks to commit a change to `main`, as "Release vX.Y.Z", signed and signed
   off, if any provider module doesn't require the core module at `vX.Y.Z`
   yet. In CI, where `CI` is set, it commits without asking.
2. Tags the core module `vX.Y.Z`, and each provider module with its directory
   as a prefix, such as `storage/awss3/vX.Y.Z`.
3. Prints the push command:

```console
git push --atomic origin main vX.Y.Z storage/awss3/vX.Y.Z ...
```

`--atomic` pushes `main` and every tag, or none of them, so the tags can't land
without their commit. Running `make tag` again changes nothing.

The pre-push hook that `make setup` installs refuses to push a release:

- whose tagged commit isn't on `main` and isn't going there in the same push,
- whose provider modules require another core version, or
- that leaves out a module's tag, or has one on another commit.
