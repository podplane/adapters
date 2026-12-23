# Secrets

A `secrets.Store` holds versioned secrets with the same lifecycle on AWS
Secrets Manager, AWS Parameter Store, Google Secret Manager, Azure Key Vault,
OpenBao, and Vault. Names follow each provider's rules unless you use
[portable names](#portable-names). For the full API, see the
[`secrets` package](https://pkg.go.dev/github.com/podplane/adapters/secrets).
In tests, use `secrets/memory`.

## Lifecycle

Secrets follow the Podplane operator's lifecycle:

- `Create` makes a new secret, and `Update` adds a version to an existing one.
  Both refuse an archived secret.
- Archiving makes a secret unreadable until it's restored.
- `Destroy` removes a secret for good.

Every provider except Parameter Store can archive. Use `secrets.Archive` and
`secrets.Restore`, which return `secrets.ErrArchiveUnsupported` and
`secrets.ErrRestoreUnsupported` where the provider can't, or check first with
`secrets.Supports`:

```go
if err := secrets.Archive(ctx, s, "/prod/db-password"); errors.Is(err, secrets.ErrArchiveUnsupported) {
	// Parameter Store: only Destroy removes a secret.
}
```

## Binary values

Values are UTF-8 text unless written with `secrets.Binary()`.
Parameter Store, Azure Key Vault, OpenBao, and Vault only hold text, so they
store binary values as padded standard base64.

Reads work like Secrets Store CSI mounts: the reader says how a value is
encoded, because providers don't record it. Read with `secrets.Binary()` too
to get the original bytes from every provider:

```go
_, err := s.Create(ctx, "/prod/tls-key", key, secrets.Binary())
v, err := s.Get(ctx, "/prod/tls-key", secrets.Binary()) // v.Value == key
```

Without it, text-only providers return the base64 text.

## Names

Each adapter takes its provider's own names and passes them through unchanged,
so an existing secret can be read by the name the provider shows:

```go
s, err := awssecretsmanager.New(ctx, awssecretsmanager.Config{})
v, err := s.Get(ctx, "/prod/db-password")
```

Names the provider can't hold are rejected with `secrets.ErrInvalidName`.

### Portable names

To use one name for a secret whichever provider holds it, wrap the store with
`secrets.WithNameMapping` and the adapter's `PortableNames`:

```go
store := secrets.WithNameMapping(s, awssecretsmanager.PortableNames)
v, err := store.Get(ctx, "prod/db-password") // reads /prod/db-password
```

This lets a program, such as the Podplane operator, move between providers
without renaming its secrets. It's opt-in: programs that read secrets other
tools created, such as Truster, use native names instead.

A portable name is a path of segments, such as
`prod-cluster/payments/api/db-password`.

`secrets.ValidateName` checks it against rules every provider can hold:

| Rule | Why |
| --- | --- |
| Segments separated by `/` | AWS, OpenBao, and Vault use `/` natively. Google and Azure have no separator, so they get a substitute. |
| Lowercase letters, digits, and `-` | Every provider allows these. Key Vault ignores case, so `DB` and `db` would collide. |
| No `-` at a segment's start or end, and no `--` | Frees `--` to separate segments on Key Vault. Matches DNS labels. |
| At most 63 bytes per segment | Fits the Kubernetes names the operator puts in segments, such as namespaces. That's a DNS label's limit. |
| At most 255 bytes in total | Google Secret Manager's limit. |
| At most 15 segments | Parameter Store's limit. |

Invalid names are rejected, never converted, so two names can't turn into the
same secret. `PortableNames` maps a valid name to the provider's form, the same
way the operator does:

| Provider | Stored as | Why |
| --- | --- | --- |
| AWS Secrets Manager | `/prod-cluster/payments/api/db-password` | IAM policies can match a path prefix. |
| AWS Parameter Store | `/prod-cluster/payments/api/db-password` | A name with levels must start with `/`. |
| Google Secret Manager | `prod-cluster_payments_api_db-password` | `/` isn't allowed, and `_` never appears in a portable name. |
| Azure Key Vault | `prod-cluster--payments--api--db-password` | Only letters, digits and `-` are allowed, up to 127 characters. |
| OpenBao and Vault | `prod-cluster/payments/api/db-password` | Paths are native. |

The wrapped store's `List` takes a portable prefix and returns portable names
in order. It skips provider names that don't map back, such as secrets other
tools created.

The wrapped store can archive whenever the store it wraps can.

For other schemes, such as a prefix per tenant, implement `secrets.NameMapper`.
