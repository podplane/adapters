// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package coordination_test

import (
	"context"
	"errors"
	"testing"

	"github.com/podplane/adapters/coordination"
	"github.com/podplane/adapters/coordination/memory"
)

// noIfMatch ignores IfMatch but enforces IfNotExist.
type noIfMatch struct{ coordination.Store }

// Put writes without IfMatch.
func (n noIfMatch) Put(ctx context.Context, key string, value []byte, opts ...coordination.PutOption) (coordination.RecordInfo, error) {
	if coordination.NewPutOptions(opts...).IfNotExist {
		return n.Store.Put(ctx, key, value, coordination.IfNotExist())
	}
	return n.Store.Put(ctx, key, value)
}

// noIfNotExist ignores IfNotExist but enforces IfMatch.
type noIfNotExist struct{ coordination.Store }

// Put writes without IfNotExist.
func (n noIfNotExist) Put(ctx context.Context, key string, value []byte, opts ...coordination.PutOption) (coordination.RecordInfo, error) {
	if v := coordination.NewPutOptions(opts...).IfMatch; v != "" {
		return n.Store.Put(ctx, key, value, coordination.IfMatch(v))
	}
	return n.Store.Put(ctx, key, value)
}

// TestCheck checks Check rejects a store that ignores either condition,
// whether it creates the probe or finds it already there.
func TestCheck(t *testing.T) {
	for _, tc := range []struct {
		name  string
		wrap  func(coordination.Store) coordination.Store
		valid bool
	}{
		{"Enforced", func(s coordination.Store) coordination.Store { return s }, true},
		{"NoIfMatch", func(s coordination.Store) coordination.Store { return noIfMatch{s} }, false},
		{"NoIfNotExist", func(s coordination.Store) coordination.Store { return noIfNotExist{s} }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := tc.wrap(memory.New())
			for range 2 { // Once to create the probe, once to reuse it.
				err := coordination.Check(t.Context(), s, "probe")
				if tc.valid && err != nil {
					t.Fatalf("Check returned %v, want nil", err)
				}
				if !tc.valid && !errors.Is(err, coordination.ErrConditionalWritesUnsupported) {
					t.Fatalf("Check returned %v, want ErrConditionalWritesUnsupported", err)
				}
			}
		})
	}
}
