# Secrets

A `secrets.Store` holds versioned secrets with the same names and lifecycle on
AWS Secrets Manager, AWS Parameter Store, Google Secret Manager, Azure Key
Vault, OpenBao, and Vault. For the full API, see the
[`secrets` package](https://pkg.go.dev/github.com/podplane/adapters/secrets).
In tests, use `secrets/memory`.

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

Portable names are paths of lowercase segments, such as
`prod-cluster/payments/api/db-password`, following the rules in
`secrets.ValidateName`. `PortableNames` maps them to the provider's form, the
same way the Podplane operator does:

| Provider | Stored as |
| --- | --- |
| AWS Secrets Manager and Parameter Store | `/prod-cluster/payments/api/db-password` |
| Google Secret Manager | `prod-cluster_payments_api_db-password` |
| Azure Key Vault | `prod-cluster--payments--api--db-password` |

The wrapped store rejects invalid names, never converting them, and its `List`
skips provider names that don't map back, such as secrets other tools created.
It can archive whenever the store it wraps can. For other naming schemes, such
as a prefix per tenant, implement `secrets.NameMapper`.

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
if err := secrets.Archive(ctx, s, "prod-cluster/payments/api/db-password"); errors.Is(err, secrets.ErrArchiveUnsupported) {
	// Parameter Store: only Destroy removes a secret.
}
```

## Binary values

Values are UTF-8 text unless written with `WriteOptions{Binary: true}`.
Parameter Store, Azure Key Vault, OpenBao, and Vault only hold text, so they store binary values
as padded standard base64, and `Get` returns that text, as the Podplane
operator's CSI mounts do.
