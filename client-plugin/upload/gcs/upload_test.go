package gcs

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"client-plugin/util"

	"golang.org/x/time/rate"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

type capturedRequest struct {
	auth string
	hops string
	body []byte
}

// newProxyReceiver starts a fake first-hop proxy that captures the request
// and replies with the given status code. Results are delivered via channel
// so assertions are race-free.
func newProxyReceiver(t *testing.T, status int) (*httptest.Server, <-chan capturedRequest) {
	t.Helper()
	captured := make(chan capturedRequest, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		captured <- capturedRequest{
			auth: r.Header.Get("Authorization"),
			hops: r.Header.Get(util.HeaderXHops),
			body: body,
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte("proxy reply"))
	}))
	t.Cleanup(srv.Close)
	return srv, captured
}

func hopsOf(srv *httptest.Server) string {
	return strings.TrimPrefix(srv.URL, "http://")
}

func TestUploadFileProxyUsesProvidedToken(t *testing.T) {
	srv, captured := newProxyReceiver(t, http.StatusOK)
	data := bytes.Repeat([]byte("gcs"), 1000)

	u := NewUpload(t.TempDir(), "bkt", "tok-abc", "", "t", testLogger())
	err := u.UploadFile(context.Background(), "obj.bin", int64(len(data)),
		hopsOf(srv), rate.NewLimiter(1<<20, 1<<20),
		io.NopCloser(bytes.NewReader(data)), true, "t", testLogger())
	if err != nil {
		t.Fatalf("UploadFile: %v", err)
	}
	got := <-captured
	if got.auth != "Bearer tok-abc" {
		t.Errorf("Authorization = %q, want %q", got.auth, "Bearer tok-abc")
	}
	if got.hops != hopsOf(srv) {
		t.Errorf("X-Hops = %q, want %q", got.hops, hopsOf(srv))
	}
	if !bytes.Equal(got.body, data) {
		t.Errorf("body mismatch: got %d bytes, want %d", len(got.body), len(data))
	}
}

// Regression for `len(u.token) >= 0` (always true): with an empty token the
// fallback GetGCPShortToken must run. A missing cred file makes it fail, and
// no request may be sent with an empty "Bearer " header.
func TestUploadFileProxyEmptyTokenFallsBack(t *testing.T) {
	srv, captured := newProxyReceiver(t, http.StatusOK)

	u := NewUpload(t.TempDir(), "bkt", "", filepath.Join(t.TempDir(), "missing-cred.json"), "t", testLogger())
	err := u.UploadFile(context.Background(), "obj.bin", 3,
		hopsOf(srv), nil, io.NopCloser(strings.NewReader("abc")), true, "t", testLogger())
	if err == nil || !strings.Contains(err.Error(), "get token") {
		t.Fatalf("expected token fallback error, got: %v", err)
	}
	select {
	case <-captured:
		t.Fatal("request must not be sent when token acquisition fails")
	default:
	}
}

func TestUploadFileProxyLocalFileMode(t *testing.T) {
	srv, captured := newProxyReceiver(t, http.StatusOK)
	dir := t.TempDir()
	data := bytes.Repeat([]byte("disk"), 512)
	if err := os.WriteFile(filepath.Join(dir, "obj.bin"), data, 0644); err != nil {
		t.Fatal(err)
	}

	u := NewUpload(dir, "bkt", "tok", "", "t", testLogger())
	err := u.UploadFile(context.Background(), "obj.bin", int64(len(data)),
		hopsOf(srv), nil, nil, false, "t", testLogger())
	if err != nil {
		t.Fatalf("UploadFile: %v", err)
	}
	if got := <-captured; !bytes.Equal(got.body, data) {
		t.Errorf("body mismatch: got %d bytes, want %d", len(got.body), len(data))
	}
}

func TestUploadFileProxyServerError(t *testing.T) {
	srv, _ := newProxyReceiver(t, http.StatusInternalServerError)

	u := NewUpload(t.TempDir(), "bkt", "tok", "", "t", testLogger())
	err := u.UploadFile(context.Background(), "obj.bin", 3,
		hopsOf(srv), nil, io.NopCloser(strings.NewReader("abc")), true, "t", testLogger())
	if err == nil || !strings.Contains(err.Error(), "upload failed: 500") {
		t.Fatalf("expected 500 error, got: %v", err)
	}
}

func TestUploadFileProxyInvalidInput(t *testing.T) {
	u := NewUpload(t.TempDir(), "bkt", "tok", "", "t", testLogger())

	if err := u.UploadFile(context.Background(), "obj.bin", 0, "", nil, nil, true, "t", testLogger()); err == nil ||
		!strings.Contains(err.Error(), "hops is empty") {
		t.Fatalf("expected empty-hops error, got: %v", err)
	}

	if err := u.UploadFile(context.Background(), "obj.bin", 0, "127.0.0.1:1", nil, nil, true, "t", testLogger()); err == nil ||
		!strings.Contains(err.Error(), "reader is nil") {
		t.Fatalf("expected nil-reader error, got: %v", err)
	}
}
