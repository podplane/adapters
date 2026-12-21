// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package googlecloudstorage

import (
	"errors"
	"fmt"
	"testing"

	gcs "cloud.google.com/go/storage"
	"google.golang.org/api/googleapi"

	"github.com/podplane/adapters/storage"
)

// TestMapError checks Google Cloud Storage errors map to the right storage
// errors and keep the library's error wrapped.
func TestMapError(t *testing.T) {
	apiErr := func(code int) error { return &googleapi.Error{Code: code} }
	tests := []struct {
		name string
		err  error
		want error // nil means no storage error.
	}{
		{"missing object", fmt.Errorf("%w: %w", gcs.ErrObjectNotExist, apiErr(404)), storage.ErrNotFound},
		{"missing bucket on list", fmt.Errorf("%w: %w", gcs.ErrBucketNotExist, apiErr(404)), storage.ErrBucketNotFound},
		{"missing bucket on upload", apiErr(404), storage.ErrBucketNotFound},
		{"failed condition", apiErr(412), storage.ErrPreconditionFailed},
		{"invalid range", apiErr(416), storage.ErrInvalidRange},
		{"forbidden", apiErr(403), nil},
	}
	sentinels := []error{storage.ErrNotFound, storage.ErrBucketNotFound, storage.ErrPreconditionFailed, storage.ErrInvalidRange}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := mapError(tc.err)
			for _, s := range sentinels {
				if errors.Is(got, s) != (s == tc.want) {
					t.Errorf("errors.Is(%v, %v) = %t, want %t", got, s, errors.Is(got, s), s == tc.want)
				}
			}
			var e *googleapi.Error
			if !errors.As(got, &e) {
				t.Errorf("%v doesn't wrap the library's error", got)
			}
		})
	}
}

// TestConditionalAcceptsQuotedVersions checks a generation quoted by
// storage.ETag works as IfMatch, and anything else fails as a condition.
func TestConditionalAcceptsQuotedVersions(t *testing.T) {
	b := &Bucket{bucket: (&gcs.Client{}).Bucket("bucket")}
	for _, v := range []storage.Version{"123", `"123"`} {
		if _, err := b.conditional("key", v, false); err != nil {
			t.Errorf("conditional(%q): %v", v, err)
		}
	}
	for _, v := range []storage.Version{`"etag"`, "0", `W/"123"`} {
		if _, err := b.conditional("key", v, false); !errors.Is(err, storage.ErrPreconditionFailed) {
			t.Errorf("conditional(%q) returned %v, want ErrPreconditionFailed", v, err)
		}
	}
}
