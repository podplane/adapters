# Coordination

A `coordination.Store` holds small records that a write replaces only if the
version its caller last read is still current. That's what leases, locks and
leader election need. For the full API, see the
[`coordination` package](https://pkg.go.dev/github.com/podplane/adapters/coordination).

It's much smaller than a bucket: `Get`, `Put` and `Delete`, with no listing.
DynamoDB and Firestore hold records natively, and `coordination.FromBucket`
keeps them as objects in any [bucket](storage.md). In tests, use
`coordination/memory`.

## Replace a record only if it hasn't changed

```go
s := coordination.FromBucket(b)
r, err := s.Get(ctx, "leader.json")
if err != nil {
	return err
}
_, err = s.Put(ctx, "leader.json", renew(r.Value), coordination.PutOptions{IfMatch: r.Version})
if errors.Is(err, coordination.ErrPreconditionFailed) {
	// Someone else wrote it first: read it again.
}
```

Set `IfNotExist` instead to create a record only if it doesn't exist.

## Check the store at startup

Some S3-compatible stores accept conditional writes and ignore them.
`coordination.Check` probes a store and fails with
`coordination.ErrConditionalWritesUnsupported` if it doesn't enforce them. Run
it once at startup, especially for a store from `FromBucket`:

```go
if err := coordination.Check(ctx, s, ".adapters-probe"); err != nil {
	return err
}
```

## Buckets

`FromBucket` uses each record's key as the object's key, so the record
`leader.json` is the object `leader.json`, at the top of the bucket.

If the bucket also holds other objects, wrap it with `storage.WithPrefix` so
the records can't clash with them:

```go
s := coordination.FromBucket(storage.WithPrefix(b, "election/"))
_, err := s.Put(ctx, "leader.json", value, coordination.PutOptions{IfNotExist: true})
```

That writes the object `election/leader.json`, next to the bucket's other
objects:

```text
data/000001.wal
election/leader.json
snapshots/latest.db
```

Your code still uses the key `leader.json`. The prefix is added and removed for
you.

## Limits

Every provider accepts the same records, and rejects anything else with
`coordination.ErrInvalidKey` or `coordination.ErrInvalidValue`:

- Keys are 1 to 512 bytes of UTF-8 and may contain `/`. Each `/`-separated
  segment is at most 84 bytes, so every key fits in a file name on buckets
  that store keys as files.
- Values are up to 64 KiB, and may be empty or binary.

## Versions

A write with a new value always makes a new version, and a version never
matches again after its record is deleted and recreated. DynamoDB and Firestore
change the version on every write. With `FromBucket` over S3, rewriting the
same value can keep the same version, so change the value each time, such as
by including a lease expiry.
