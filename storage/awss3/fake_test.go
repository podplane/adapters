// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package awss3

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/podplane/adapters/storage"
)

// fakeS3 serves the requests a test needs, recording what it received.
type fakeS3 struct {
	mu sync.Mutex
	// parts holds each uploaded part's size, by part number.
	parts map[int]int
	// completions counts CompleteMultipartUpload requests, and aborts
	// AbortMultipartUpload requests.
	completions, aborts int
	// completeStatus is the status completions get.
	completeStatus int
}

// ServeHTTP answers the multipart upload API, and serves every GET as a
// whole object, ignoring Range, as a broken store would.
func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	q := r.URL.Query()
	switch {
	case r.Method == http.MethodGet:
		w.Header().Set("ETag", `"whole"`)
		_, _ = io.WriteString(w, "0123456789")
	case r.Method == http.MethodPost && q.Has("uploads"):
		_, _ = io.WriteString(w, `<InitiateMultipartUploadResult><UploadId>upload-1</UploadId></InitiateMultipartUploadResult>`)
	case r.Method == http.MethodPut && q.Has("partNumber"):
		n, _ := strconv.Atoi(q.Get("partNumber"))
		data, _ := io.ReadAll(r.Body)
		f.parts[n] = len(data)
		w.Header().Set("ETag", `"part-`+strconv.Itoa(n)+`"`)
	case r.Method == http.MethodPost && q.Has("uploadId"):
		f.completions++
		w.WriteHeader(f.completeStatus)
		if f.completeStatus == http.StatusPreconditionFailed {
			_, _ = io.WriteString(w, `<Error><Code>PreconditionFailed</Code><Message>At least one of the pre-conditions you specified did not hold</Message></Error>`)
			return
		}
		_, _ = io.WriteString(w, `<CompleteMultipartUploadResult><ETag>"done-2"</ETag></CompleteMultipartUploadResult>`)
	case r.Method == http.MethodDelete && q.Has("uploadId"):
		f.aborts++
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "unexpected "+r.Method+" "+r.URL.String(), http.StatusNotImplemented)
	}
}

// newFake returns a fake S3 and a Bucket that uses it.
func newFake(t *testing.T, completeStatus int) (*fakeS3, *Bucket) {
	t.Helper()
	fake := &fakeS3{parts: map[int]int{}, completeStatus: completeStatus}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	client := s3.New(s3.Options{
		Region:       "us-east-1",
		BaseEndpoint: aws.String(srv.URL),
		UsePathStyle: true,
		Credentials:  aws.AnonymousCredentials{},
	})
	return fake, NewFromClient(client, Config{Bucket: "bucket"})
}

// TestGetRejectsIgnoredRange checks a ranged read fails if the store sends
// the whole object instead of the range.
func TestGetRejectsIgnoredRange(t *testing.T) {
	_, b := newFake(t, http.StatusOK)
	if _, _, err := b.Get(t.Context(), "key", storage.GetOptions{Offset: 2, Length: 3}); err == nil || !strings.Contains(err.Error(), "ignored the range") {
		t.Errorf("ranged Get from a store that ignores Range returned %v, want an error", err)
	}
	r, _, err := b.Get(t.Context(), "key", storage.GetOptions{})
	if err != nil {
		t.Fatalf("whole Get: %v", err)
	}
	_ = r.Close()
}

// TestMultipartUpload checks a body of unknown size over one part is split
// into full parts and a short last part, and completed.
func TestMultipartUpload(t *testing.T) {
	fake, b := newFake(t, http.StatusOK)
	body := io.MultiReader(bytes.NewReader(make([]byte, 2*partSize+5)))
	info, err := b.Put(t.Context(), "key", body, -1, storage.PutOptions{IfNotExist: true})
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	want := map[int]int{1: partSize, 2: partSize, 3: 5}
	if len(fake.parts) != len(want) || fake.parts[1] != want[1] || fake.parts[2] != want[2] || fake.parts[3] != want[3] {
		t.Errorf("uploaded parts of sizes %v, want %v", fake.parts, want)
	}
	if info.Size != 2*partSize+5 || info.Version != `"done-2"` || fake.completions != 1 || fake.aborts != 0 {
		t.Errorf("Put returned %+v after %d completions and %d aborts, want size %d, version \"done-2\", 1 completion and no aborts", info, fake.completions, fake.aborts, 2*partSize+5)
	}
}

// TestMultipartUploadExactParts checks a body of unknown size that ends on
// a part boundary sends no empty part.
func TestMultipartUploadExactParts(t *testing.T) {
	fake, b := newFake(t, http.StatusOK)
	if _, err := b.Put(t.Context(), "key", io.MultiReader(bytes.NewReader(make([]byte, 2*partSize))), -1, storage.PutOptions{}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if len(fake.parts) != 2 {
		t.Errorf("uploaded parts of sizes %v, want 2 full parts", fake.parts)
	}
}

// TestMultipartUploadFailedCondition checks a completion that fails its
// condition reports ErrPreconditionFailed, isn't retried, and aborts the
// upload so its parts don't linger.
func TestMultipartUploadFailedCondition(t *testing.T) {
	fake, b := newFake(t, http.StatusPreconditionFailed)
	_, err := b.Put(t.Context(), "key", io.MultiReader(bytes.NewReader(make([]byte, partSize+1))), -1, storage.PutOptions{IfNotExist: true})
	if !errors.Is(err, storage.ErrPreconditionFailed) {
		t.Errorf("Put returned %v, want ErrPreconditionFailed", err)
	}
	if fake.completions != 1 || fake.aborts != 1 {
		t.Errorf("sent %d completions and %d aborts, want 1 of each", fake.completions, fake.aborts)
	}
}

// TestMultipartUploadShortBody checks a body shorter than its size fails
// and aborts the upload.
func TestMultipartUploadShortBody(t *testing.T) {
	fake, b := newFake(t, http.StatusOK)
	_, err := b.putMultipart(t.Context(), "key", bytes.NewReader(make([]byte, partSize+1)), partSize+10, nil, storage.PutOptions{})
	if err == nil || !strings.Contains(err.Error(), "expected") {
		t.Errorf("putMultipart of a short body returned %v, want a size error", err)
	}
	if fake.completions != 0 || fake.aborts != 1 {
		t.Errorf("sent %d completions and %d aborts, want none and 1", fake.completions, fake.aborts)
	}
}

// TestPartSizeFor checks parts grow only when an object wouldn't fit in
// maxParts of the usual size.
func TestPartSizeFor(t *testing.T) {
	tests := []struct{ size, want int64 }{
		{-1, partSize},
		{6 << 30, partSize},
		{maxParts * partSize, partSize},
		{maxParts*partSize + 1, partSize + 1},
		{5 << 40, (5<<40 + maxParts - 1) / maxParts},
	}
	for _, tc := range tests {
		if got := partSizeFor(tc.size); got != tc.want {
			t.Errorf("partSizeFor(%d) = %d, want %d", tc.size, got, tc.want)
		}
		if tc.size > 0 && partSizeFor(tc.size)*maxParts < tc.size {
			t.Errorf("parts of %d bytes can't hold %d bytes", partSizeFor(tc.size), tc.size)
		}
	}
}
