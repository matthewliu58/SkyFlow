package s3client

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"client-plugin/ratelimit"

	"golang.org/x/time/rate"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// Regression: with a non-nil limiter the old code left uploadBody nil
// (rate-limit branch commented out), uploading an empty object.
func TestWrapUploadBodyWithLimiter(t *testing.T) {
	data := bytes.Repeat([]byte("x"), 8*1024)
	src := bytes.NewReader(data)
	limiter := rate.NewLimiter(4096, 4096) // 4KB/s, 4KB burst

	body := wrapUploadBody(context.Background(), src, limiter)
	if body == nil {
		t.Fatal("uploadBody must not be nil when a limiter is provided")
	}
	if _, ok := body.(*ratelimit.RateLimitedReader); !ok {
		t.Fatalf("expected *RateLimitedReader, got %T", body)
	}

	start := time.Now()
	var got []byte
	buf := make([]byte, 1024)
	for {
		n, err := body.Read(buf)
		got = append(got, buf[:n]...)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("read: %v", err)
		}
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("content mismatch: got %d bytes, want %d", len(got), len(data))
	}
	// 8KB at 4KB/s with a 4KB burst must take at least ~1s.
	if elapsed := time.Since(start); elapsed < 800*time.Millisecond {
		t.Errorf("rate limiter not applied: 8KB read took only %v", elapsed)
	}
}

func TestWrapUploadBodyNilLimiter(t *testing.T) {
	src := bytes.NewReader([]byte("abc"))
	if body := wrapUploadBody(context.Background(), src, nil); body != io.Reader(src) {
		t.Fatalf("nil limiter should pass the source through, got %T", body)
	}
}

type capturedPut struct {
	path string
	body []byte
}

// newFakeS3 starts a path-style S3-compatible endpoint capturing PutObject.
// Plain HTTP requires a seekable body for SigV4 payload signing (production
// AWS endpoints use TLS, where streaming bodies are fine), so the e2e tests
// below use seekable sources without a limiter.
func newFakeS3(t *testing.T) (*httptest.Server, <-chan capturedPut) {
	t.Helper()
	captured := make(chan capturedPut, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		captured <- capturedPut{path: r.URL.Path, body: body}
		w.Header().Set("ETag", "\"fake-etag\"")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	return srv, captured
}

// seekableReadCloser keeps io.Seeker visible through io.ReadCloser so the
// SDK can sign the payload over plain HTTP.
type seekableReadCloser struct{ *bytes.Reader }

func (seekableReadCloser) Close() error { return nil }

func TestUploadFileE2E(t *testing.T) {
	for _, inMemory := range []bool{true, false} {
		name := "disk"
		if inMemory {
			name = "memory"
		}
		t.Run(name, func(t *testing.T) {
			srv, captured := newFakeS3(t)
			dir := t.TempDir()
			data := bytes.Repeat([]byte("s3payload"), 1000)
			if !inMemory {
				if err := os.WriteFile(filepath.Join(dir, "obj.bin"), data, 0644); err != nil {
					t.Fatal(err)
				}
			}

			u := NewUpload(dir, "bkt", "us-east-1", "ak", "sk", srv.URL, true, "t", testLogger())
			var reader io.ReadCloser
			if inMemory {
				reader = seekableReadCloser{bytes.NewReader(data)}
			}
			err := u.UploadFile(context.Background(), "obj.bin", int64(len(data)), "",
				nil, reader, inMemory, "t", testLogger())
			if err != nil {
				t.Fatalf("UploadFile: %v", err)
			}
			got := <-captured
			if got.path != "/bkt/obj.bin" {
				t.Errorf("path = %q, want /bkt/obj.bin", got.path)
			}
			if !bytes.Equal(got.body, data) {
				t.Errorf("uploaded body mismatch: got %d bytes, want %d", len(got.body), len(data))
			}
		})
	}
}

func TestUploadFileInvalidInput(t *testing.T) {
	u := NewUpload(t.TempDir(), "bkt", "us-east-1", "ak", "sk", "http://127.0.0.1:1", true, "t", testLogger())

	if err := u.UploadFile(context.Background(), "obj.bin", 0, "", nil, nil, true, "t", testLogger()); err == nil {
		t.Fatal("expected error for nil reader in memory mode")
	}

	if err := u.UploadFile(context.Background(), "missing.bin", 0, "", nil, nil, false, "t", testLogger()); err == nil {
		t.Fatal("expected error for missing local file")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := u.UploadFile(ctx, "obj.bin", 0, "", nil, nil, true, "t", testLogger()); err == nil {
		t.Fatal("expected error for canceled context")
	}
}
