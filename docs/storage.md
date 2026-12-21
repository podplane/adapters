# Object storage

A `storage.Bucket` stores objects by key, with the same behaviour on Amazon S3
and S3-compatible stores, Google Cloud Storage, and a local directory. For the
full API, see the [`storage` package](https://pkg.go.dev/github.com/podplane/adapters/storage).

## Open a bucket

```go
b, err := awss3.New(ctx, awss3.Config{Bucket: "my-bucket"})
if err != nil {
	return err
}
```

`aws-s3` also works with S3-compatible stores such as SeaweedFS: set
`Endpoint` and `PathStyle` in its `Config`.

In tests, use `storage/memory`.

## Conditional writes

Every object has a version. Pass it back as `IfMatch` to write only if the
object hasn't changed since you read it, or set `IfNotExist` to create it only
if it doesn't exist:

```go
data, info, err := storage.ReadAll(ctx, b, "state.json")
if err != nil {
	return err
}
_, err = storage.PutBytes(ctx, b, "state.json", update(data), storage.PutOptions{IfMatch: info.Version})
if errors.Is(err, storage.ErrPreconditionFailed) {
	// Someone else wrote it first: read it again and retry.
}
```

Some S3-compatible stores accept these conditions and ignore them. Code that
relies on them, such as leader election, should check at startup:

```go
if err := storage.CheckConditionalWrites(ctx, b, ".adapters-probe"); err != nil {
	return err
}
```

For leases and leader election, use a [coordination store](coordination.md)
instead. `coordination.FromBucket` turns a bucket into one, and the same code
then also runs on DynamoDB and Firestore.

## Missing buckets

A missing bucket fails every write and `List` with `storage.ErrBucketNotFound`,
but some providers report it as a missing object on `Head`, `Get` or `Delete`.
A program that only reads from a bucket, such as one that serves its files,
should list one object at startup, so a misconfigured bucket name fails then
rather than looking empty:

```go
if _, err := b.List(ctx, storage.ListOptions{Limit: 1}); err != nil {
	return err
}
```

## Copies and batch deletes

Server-side copy and batch deletes aren't available on every provider. Use
`storage.Copy` and `storage.DeleteBatch`, which use the provider's own support
where it exists and fall back to `Get`, `Put` and `Delete` where it doesn't.
`storage.Supports` reports which a bucket has.

## Streaming, metadata and prefixes

- `Put` streams its body. Pass -1 as the size when you don't know it, such as
  for a network stream, and the adapter uses a multipart or resumable upload if
  the body turns out to need one.
- Objects can carry custom metadata in `PutOptions.Metadata`, limited by
  `storage.ValidateMetadata` to lowercase keys and ASCII values that every
  provider returns unchanged. `Head` reports it, but `Get` and `List` don't.
- `storage.WithPrefix` keeps a caller's objects under a key prefix, such as one
  per tenant.
- `storage.ETag` turns a version into an HTTP entity tag that every adapter
  accepts back.
