// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package awsdynamodb

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/podplane/adapters/coordination"
)

// Config configures a Store. Credentials come from the AWS SDK's default
// chain, such as environment variables, shared config files and instance
// roles, and are never read from configuration files.
type Config struct {
	// Table is the table's name.
	Table string `json:"table"`
	// Region is the table's region. It defaults to the SDK's, such as from
	// AWS_REGION.
	Region string `json:"region"`
	// Endpoint overrides the DynamoDB endpoint, such as for an emulator.
	Endpoint string `json:"endpoint"`
	// Profile is the shared config profile to use, if not the default.
	Profile string `json:"profile"`
}

// Store is a coordination.Store backed by a DynamoDB table.
type Store struct {
	client *dynamodb.Client
	table  string
}

var _ coordination.Store = (*Store)(nil)

// Attribute names. key and value are reserved words in DynamoDB
// expressions, so expressions refer to them through placeholders.
const (
	keyAttr     = "key"
	valueAttr   = "value"
	versionAttr = "version"
)

// New returns a Store for cfg, with a client configured from it.
func New(ctx context.Context, cfg Config) (*Store, error) {
	if cfg.Table == "" {
		return nil, errors.New("awsdynamodb: table is required")
	}
	var opts []func(*config.LoadOptions) error
	if cfg.Region != "" {
		opts = append(opts, config.WithRegion(cfg.Region))
	}
	if cfg.Profile != "" {
		opts = append(opts, config.WithSharedConfigProfile(cfg.Profile))
	}
	awsCfg, err := config.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("awsdynamodb: loading AWS config: %w", err)
	}
	client := dynamodb.NewFromConfig(awsCfg, func(o *dynamodb.Options) {
		if cfg.Endpoint != "" {
			o.BaseEndpoint = aws.String(cfg.Endpoint)
		}
	})
	return NewFromClient(client, cfg.Table), nil
}

// NewFromClient returns a Store for table that uses client.
func NewFromClient(client *dynamodb.Client, table string) *Store {
	return &Store{client: client, table: table}
}

// Get returns a record's current version, with a strongly consistent read.
func (s *Store) Get(ctx context.Context, key string) (coordination.Record, error) {
	if err := coordination.ValidateKey(key); err != nil {
		return coordination.Record{}, fmt.Errorf("get: %w", err)
	}
	out, err := s.client.GetItem(ctx, &dynamodb.GetItemInput{
		TableName:      aws.String(s.table),
		Key:            itemKey(key),
		ConsistentRead: aws.Bool(true),
	})
	if err != nil {
		return coordination.Record{}, fmt.Errorf("get %s: %w", key, err)
	}
	if out.Item == nil {
		return coordination.Record{}, fmt.Errorf("get %s: %w", key, coordination.ErrNotFound)
	}
	value, ok := out.Item[valueAttr].(*types.AttributeValueMemberB)
	if !ok {
		return coordination.Record{}, fmt.Errorf("get %s: item has no binary %s attribute", key, valueAttr)
	}
	version := itemVersion(out.Item)
	if version == "" {
		return coordination.Record{}, fmt.Errorf("get %s: item has no string %s attribute", key, versionAttr)
	}
	return coordination.Record{Key: key, Value: value.Value, Version: version}, nil
}

// Put writes a record with one PutItem request, as a new random version.
// The SDK retries it as usual: if a retried conditional write fails its
// condition, but the stored item has this Put's version, an earlier attempt
// succeeded and lost its response, so Put succeeds.
func (s *Store) Put(ctx context.Context, key string, value []byte, options ...coordination.PutOption) (coordination.RecordInfo, error) {
	opts := coordination.NewPutOptions(options...)
	if err := coordination.ValidatePut(key, value, opts); err != nil {
		return coordination.RecordInfo{}, fmt.Errorf("put: %w", err)
	}
	version := coordination.Version(rand.Text())
	in := &dynamodb.PutItemInput{
		TableName: aws.String(s.table),
		Item: map[string]types.AttributeValue{
			keyAttr:     &types.AttributeValueMemberS{Value: key},
			valueAttr:   &types.AttributeValueMemberB{Value: value},
			versionAttr: &types.AttributeValueMemberS{Value: string(version)},
		},
	}
	switch {
	case opts.IfNotExist:
		in.ConditionExpression = aws.String("attribute_not_exists(#key)")
		in.ExpressionAttributeNames = map[string]string{"#key": keyAttr}
	case opts.IfMatch != "":
		in.ConditionExpression = aws.String("#version = :version")
		in.ExpressionAttributeNames = map[string]string{"#version": versionAttr}
		in.ExpressionAttributeValues = map[string]types.AttributeValue{":version": &types.AttributeValueMemberS{Value: string(opts.IfMatch)}}
	}
	if in.ConditionExpression != nil {
		in.ReturnValuesOnConditionCheckFailure = types.ReturnValuesOnConditionCheckFailureAllOld
	}
	_, err := s.client.PutItem(ctx, in)
	var failed *types.ConditionalCheckFailedException
	switch {
	case err == nil:
	case errors.As(err, &failed) && itemVersion(failed.Item) == version:
		// An earlier attempt of this Put wrote it, and the SDK retried.
	case errors.As(err, &failed):
		return coordination.RecordInfo{}, fmt.Errorf("put %s: %w: %w", key, coordination.ErrPreconditionFailed, err)
	default:
		return coordination.RecordInfo{}, fmt.Errorf("put %s: %w", key, err)
	}
	return coordination.RecordInfo{Key: key, Version: version}, nil
}

// Delete deletes a record.
func (s *Store) Delete(ctx context.Context, key string) error {
	if err := coordination.ValidateKey(key); err != nil {
		return fmt.Errorf("delete: %w", err)
	}
	if _, err := s.client.DeleteItem(ctx, &dynamodb.DeleteItemInput{TableName: aws.String(s.table), Key: itemKey(key)}); err != nil {
		return fmt.Errorf("delete %s: %w", key, err)
	}
	return nil
}

// itemKey returns the primary key of key's item.
func itemKey(key string) map[string]types.AttributeValue {
	return map[string]types.AttributeValue{keyAttr: &types.AttributeValueMemberS{Value: key}}
}

// itemVersion returns an item's version, or "" if it has none. Put never
// writes an empty version, so "" never matches one.
func itemVersion(item map[string]types.AttributeValue) coordination.Version {
	v, ok := item[versionAttr].(*types.AttributeValueMemberS)
	if !ok {
		return ""
	}
	return coordination.Version(v.Value)
}
