// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package awss3

import (
	"errors"
	"net/http"
	"testing"

	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/podplane/adapters/storage"
)

// apiError returns an error shaped like the SDK's for an HTTP response.
func apiError(status int, code string) error {
	return &smithy.OperationError{
		ServiceID:     "S3",
		OperationName: "PutObject",
		Err: &smithyhttp.ResponseError{
			Response: &smithyhttp.Response{Response: &http.Response{StatusCode: status}},
			Err:      &smithy.GenericAPIError{Code: code, Message: "message"},
		},
	}
}

// TestMapError checks S3 errors map to the right storage errors and keep
// the SDK's error wrapped.
func TestMapError(t *testing.T) {
	tests := []struct {
		name    string
		err     error
		ifMatch storage.Version
		want    error // nil means no storage error.
	}{
		{"missing key", apiError(404, "NoSuchKey"), "", storage.ErrNotFound},
		{"missing key on HEAD", apiError(404, "NotFound"), "", storage.ErrNotFound},
		{"missing bucket", apiError(404, "NoSuchBucket"), "", storage.ErrBucketNotFound},
		{"failed condition", apiError(412, "PreconditionFailed"), "", storage.ErrPreconditionFailed},
		{"failed condition without a code", apiError(412, ""), "", storage.ErrPreconditionFailed},
		{"conflicting request", apiError(409, "ConditionalRequestConflict"), "", storage.ErrConflict},
		{"other conflict", apiError(409, "OperationAborted"), "", nil},
		{"invalid range", apiError(416, "InvalidRange"), "", storage.ErrInvalidRange},
		{"IfMatch on a missing object", apiError(404, "NoSuchKey"), `"etag"`, storage.ErrPreconditionFailed},
		{"forbidden", apiError(403, "AccessDenied"), "", nil},
	}
	sentinels := []error{storage.ErrNotFound, storage.ErrBucketNotFound, storage.ErrPreconditionFailed, storage.ErrConflict, storage.ErrInvalidRange}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := conditionalError(tc.err, tc.ifMatch)
			for _, s := range sentinels {
				if errors.Is(got, s) != (s == tc.want) {
					t.Errorf("errors.Is(%v, %v) = %t, want %t", got, s, errors.Is(got, s), s == tc.want)
				}
			}
			var apiErr smithy.APIError
			if !errors.As(got, &apiErr) {
				t.Errorf("%v doesn't wrap the SDK's error", got)
			}
		})
	}
}

// TestRangeTotal checks the object size is parsed from Content-Range headers.
func TestRangeTotal(t *testing.T) {
	tests := []struct {
		header string
		want   int64
		ok     bool
	}{
		{"bytes 0-9/10", 10, true},
		{"bytes 5-5/6", 6, true},
		{"bytes */10", 10, true},
		{"bytes 0-9/*", 0, false},
		{"", 0, false},
	}
	for _, tc := range tests {
		if got, ok := rangeTotal(tc.header); got != tc.want || ok != tc.ok {
			t.Errorf("rangeTotal(%q) = %d, %t, want %d, %t", tc.header, got, ok, tc.want, tc.ok)
		}
	}
}
