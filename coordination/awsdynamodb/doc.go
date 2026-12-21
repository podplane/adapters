// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

// Package awsdynamodb provides a coordination.Store backed by an Amazon
// DynamoDB table, for the "aws-dynamodb" coordination provider.
//
// The table must already exist, with a string partition key named key and
// no sort key. Each record is one item holding key (S), value (B) and
// version (S). Use a single-region table, not a global table: strongly
// consistent reads only exist within one region, and global tables resolve
// concurrent writes in different regions by keeping the last, which would
// let two writers both win a condition.
//
// The Store needs dynamodb:GetItem, dynamodb:PutItem and dynamodb:DeleteItem
// on the table. Get uses strongly consistent reads.
//
// Every Put writes a new random version, chosen before the request, so Put
// returns it without reading the item back, and no version repeats, even
// after a delete. Conditional writes ask DynamoDB to return the stored item
// when their condition fails, so a write that the SDK retried after losing
// its response sees its own version and succeeds. The one false failure
// left: if the write landed and someone else replaced it before the retry,
// Put returns coordination.ErrPreconditionFailed, which is right for a
// lease, because someone else holds it now.
package awsdynamodb
