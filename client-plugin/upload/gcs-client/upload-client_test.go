package gcsclient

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
	"time"

	"golang.org/x/time/rate"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// newFakeGCS starts a GCS JSON-API emulator (via STORAGE_EMULATOR_HOST) that
// accepts object uploads. When fail=true the upload request is rejected with
// 400, which surfaces as a wc.Close() error.
func newFakeGCS(t *testing.T, fail bool) (*httptest.Server, <-chan []byte) {
	t.Helper()
	bodies := make(chan []byte, 4)
	var srv *httptest.Server

	respond := func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodies <- body
		w.Header().Set("Content-Type", "application/json")
		if fail {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"code":400,"message":"upload rejected"}}`)
			return
		}
		_, _ = io.WriteString(w, `{"bucket":"bkt","name":"obj.bin"}`)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/upload/storage/v1/b/bkt/o", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("uploadType") == "resumable" {
			w.Header().Set("Location", srv.URL+"/upload/session/1")
			w.WriteHeader(http.StatusOK)
			return
		}
		respond(w, r) // multipart (single-shot) upload
	})
	mux.HandleFunc("/upload/session/1", respond)
	srv = httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	t.Setenv("STORAGE_EMULATOR_HOST", strings.TrimPrefix(srv.URL, "http://"))
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
	return srv, bodies
}

// Regression: wc.Close() finalizes the GCS object; its error used to be
// swallowed by a log-only defer, reporting success for a failed upload.
func TestUploadFilePropagatesCloseError(t *testing.T) {
	for _, inMemory := range []bool{true, false} {
		name := "disk"
		if inMemory {
			name = "memory"
		}
		t.Run(name, func(t *testing.T) {
			_, _ = newFakeGCS(t, true)
			dir := t.TempDir()
			data := []byte("hello gcs")
			if !inMemory {
				if err := os.WriteFile(filepath.Join(dir, "obj.bin"), data, 0644); err != nil {
					t.Fatal(err)
				}
			}

			u := NewUpload(dir, "bkt", "", "t", testLogger())
			var reader io.ReadCloser
			if inMemory {
				reader = io.NopCloser(bytes.NewReader(data))
			}
			err := u.UploadFile(context.Background(), "obj.bin", int64(len(data)), "",
				nil, reader, inMemory, "t", testLogger())
			if err == nil {
				t.Fatal("expected upload failure when finalize is rejected, got nil")
			}
			if !strings.Contains(err.Error(), "finalize") {
				t.Fatalf("expected finalize error, got: %v", err)
			}
		})
	}
}

func TestUploadFileSuccess(t *testing.T) {
	for _, inMemory := range []bool{true, false} {
		name := "disk"
		if inMemory {
			name = "memory"
		}
		t.Run(name, func(t *testing.T) {
			_, bodies := newFakeGCS(t, false)
			dir := t.TempDir()
			data := bytes.Repeat([]byte("gcsdata"), 100)
			if !inMemory {
				if err := os.WriteFile(filepath.Join(dir, "obj.bin"), data, 0644); err != nil {
					t.Fatal(err)
				}
			}

			u := NewUpload(dir, "bkt", "", "t", testLogger())
			var reader io.ReadCloser
			if inMemory {
				reader = io.NopCloser(bytes.NewReader(data))
			}
			err := u.UploadFile(context.Background(), "obj.bin", int64(len(data)), "",
				nil, reader, inMemory, "t", testLogger())
			if err != nil {
				t.Fatalf("UploadFile: %v", err)
			}
			// Multipart bodies carry metadata + media; payload must appear verbatim.
			if got := <-bodies; !bytes.Contains(got, data) {
				t.Errorf("uploaded body (%d bytes) does not contain payload", len(got))
			}
		})
	}
}

// Regression: the rateLimiter parameter used to be ignored, so direct GCS
// uploads were never throttled. With a limiter the copy must be paced.
func TestUploadFileAppliesLimiter(t *testing.T) {
	for _, inMemory := range []bool{true, false} {
		name := "disk"
		if inMemory {
			name = "memory"
		}
		t.Run(name, func(t *testing.T) {
			_, bodies := newFakeGCS(t, false)
			dir := t.TempDir()
			data := bytes.Repeat([]byte("x"), 8*1024)
			if !inMemory {
				if err := os.WriteFile(filepath.Join(dir, "obj.bin"), data, 0644); err != nil {
					t.Fatal(err)
				}
			}

			u := NewUpload(dir, "bkt", "", "t", testLogger())
			var reader io.ReadCloser
			if inMemory {
				reader = io.NopCloser(bytes.NewReader(data))
			}
			limiter := rate.NewLimiter(4096, 4096) // 4KB/s, 4KB burst

			start := time.Now()
			err := u.UploadFile(context.Background(), "obj.bin", int64(len(data)), "",
				limiter, reader, inMemory, "t", testLogger())
			if err != nil {
				t.Fatalf("UploadFile: %v", err)
			}
			// 8KB at 4KB/s with a 4KB burst must take at least ~1s.
			if elapsed := time.Since(start); elapsed < 800*time.Millisecond {
				t.Errorf("limiter not applied: 8KB upload took only %v", elapsed)
			}
			if got := <-bodies; !bytes.Contains(got, data) {
				t.Errorf("uploaded body (%d bytes) does not contain payload", len(got))
			}
		})
	}
}

func TestUploadFileInvalidInput(t *testing.T) {
	_, _ = newFakeGCS(t, false)
	u := NewUpload(t.TempDir(), "bkt", "", "t", testLogger())

	if err := u.UploadFile(context.Background(), "obj.bin", 0, "", nil, nil, true, "t", testLogger()); err == nil {
		t.Fatal("expected error for nil reader in memory mode")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := u.UploadFile(ctx, "obj.bin", 0, "", nil, nil, true, "t", testLogger()); err == nil {
		t.Fatal("expected error for canceled context")
	}
}
