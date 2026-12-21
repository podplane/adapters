// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

// Package googlefirestore provides a coordination.Store backed by a
// Firestore collection, for the "google-firestore" coordination provider.
// It needs a database in native mode; Datastore mode is a different API.
//
// Each record is one document in Config.Collection, whose ID is the key in
// unpadded base64url, holding key (string, the original key, so the console
// stays readable), value (bytes) and token (string).
//
// Versions are documents' update times, in RFC 3339 format with nanoseconds,
// in UTC. A document's update time increases with each change, and a
// document recreated after a delete gets a later one, so no version
// repeats. Every write stores a new random token, so every write changes the
// document and its version. Get reads are strongly consistent.
//
// Each Put is one write with Firestore's own precondition: Create for
// IfNotExist, and Update with a last update time for IfMatch. Firestore's
// client retries a commit whose response it loses. When a retried write
// fails its condition, Put reads the document, and succeeds if it holds the
// write's token. The one false failure left: if the write landed and
// someone else replaced it before the retry, Put returns
// coordination.ErrPreconditionFailed, which is right for a lease, because
// someone else holds it now.
//
// Nothing queries the collection, so its fields can be exempt from
// single-field indexing.
package googlefirestore
