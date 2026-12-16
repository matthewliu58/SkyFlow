package remoteclient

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

	"client-plugin/util"

	"golang.org/x/time/rate"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

type capturedChunk struct {
	fileName  string
	chunkName string
	body      []byte
}

// newChunkReceiver mimics api.ChunkUploadHandler: multipart body with a
// "file" field plus X-File-Name / X-Chunk-Name headers.
func newChunkReceiver(t *testing.T, status int) (*httptest.Server, <-chan capturedChunk) {
	t.Helper()
	captured := make(chan capturedChunk, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mr, err := r.MultipartReader()
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var body []byte
		for {
			part, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if part.FormName() == "file" {
				body, _ = io.ReadAll(part)
			}
			part.Close()
		}
		captured <- capturedChunk{
			fileName:  r.Header.Get(util.HeaderFileName),
			chunkName: r.Header.Get(util.HeaderChunkName),
			body:      body,
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	return srv, captured
}

func TestUploadFileBothModes(t *testing.T) {
	for _, inMemory := range []bool{true, false} {
		name := "disk"
		if inMemory {
			name = "memory"
		}
		t.Run(name, func(t *testing.T) {
			srv, captured := newChunkReceiver(t, http.StatusOK)
			dir := t.TempDir()
			data := bytes.Repeat([]byte("chunk"), 200)
			if !inMemory {
				if err := os.WriteFile(filepath.Join(dir, "obj.part.0"), data, 0644); err != nil {
					t.Fatal(err)
				}
			}

			u := NewUpload(srv.URL, dir, "t", testLogger())
			var reader io.ReadCloser
			if inMemory {
				reader = io.NopCloser(bytes.NewReader(data))
			}
			err := u.UploadFile(context.Background(), "obj.part.0", int64(len(data)), "",
				nil, reader, inMemory, "t", testLogger())
			if err != nil {
				t.Fatalf("UploadFile: %v", err)
			}
			got := <-captured
			if got.fileName != "obj.part.0" || got.chunkName != "obj.part.0" {
				t.Errorf("headers = %q/%q", got.fileName, got.chunkName)
			}
			if !bytes.Equal(got.body, data) {
				t.Errorf("body mismatch: got %d bytes, want %d", len(got.body), len(data))
			}
		})
	}
}

// Regression: the rateLimiter parameter used to be ignored, so chunk
// uploads to the remote receiver were never throttled.
func TestUploadFileAppliesLimiter(t *testing.T) {
	for _, inMemory := range []bool{true, false} {
		name := "disk"
		if inMemory {
			name = "memory"
		}
		t.Run(name, func(t *testing.T) {
			srv, captured := newChunkReceiver(t, http.StatusOK)
			dir := t.TempDir()
			data := bytes.Repeat([]byte("x"), 8*1024)
			if !inMemory {
				if err := os.WriteFile(filepath.Join(dir, "obj.part.0"), data, 0644); err != nil {
					t.Fatal(err)
				}
			}

			u := NewUpload(srv.URL, dir, "t", testLogger())
			var reader io.ReadCloser
			if inMemory {
				reader = io.NopCloser(bytes.NewReader(data))
			}
			limiter := rate.NewLimiter(4096, 4096) // 4KB/s, 4KB burst

			start := time.Now()
			err := u.UploadFile(context.Background(), "obj.part.0", int64(len(data)), "",
				limiter, reader, inMemory, "t", testLogger())
			if err != nil {
				t.Fatalf("UploadFile: %v", err)
			}
			// 8KB at 4KB/s with a 4KB burst must take at least ~1s.
			if elapsed := time.Since(start); elapsed < 800*time.Millisecond {
				t.Errorf("limiter not applied: 8KB upload took only %v", elapsed)
			}
			if got := <-captured; !bytes.Equal(got.body, data) {
				t.Errorf("body mismatch: got %d bytes, want %d", len(got.body), len(data))
			}
		})
	}
}

func TestUploadFileServerError(t *testing.T) {
	srv, _ := newChunkReceiver(t, http.StatusInternalServerError)
	u := NewUpload(srv.URL, t.TempDir(), "t", testLogger())
	err := u.UploadFile(context.Background(), "obj.part.0", 3, "",
		nil, io.NopCloser(strings.NewReader("abc")), true, "t", testLogger())
	if err == nil || !strings.Contains(err.Error(), "status code 500") {
		t.Fatalf("expected 500 error, got: %v", err)
	}
}

func TestUploadFileInvalidInput(t *testing.T) {
	dir := t.TempDir()
	u := NewUpload("http://127.0.0.1:1", dir, "t", testLogger())
	logger := testLogger()

	if err := u.UploadFile(context.Background(), "obj", 0, "", nil, nil, true, "t", logger); err == nil {
		t.Fatal("expected error for nil reader in memory mode")
	}
	if err := u.UploadFile(context.Background(), "missing", 0, "", nil, nil, false, "t", logger); err == nil {
		t.Fatal("expected error for missing chunk file")
	}
	if err := os.WriteFile(filepath.Join(dir, "empty"), nil, 0644); err != nil {
		t.Fatal(err)
	}
	if err := u.UploadFile(context.Background(), "empty", 0, "", nil, nil, false, "t", logger); err == nil {
		t.Fatal("expected error for empty chunk file")
	}
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := u.UploadFile(context.Background(), "sub", 0, "", nil, nil, false, "t", logger); err == nil {
		t.Fatal("expected error for directory")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := u.UploadFile(ctx, "obj", 0, "", nil, nil, true, "t", logger); err == nil {
		t.Fatal("expected error for canceled context")
	}

	// Unreachable server: request send must fail.
	if err := u.UploadFile(context.Background(), "obj", 3, "", nil,
		io.NopCloser(strings.NewReader("abc")), true, "t", logger); err == nil {
		t.Fatal("expected error for unreachable server")
	}
}
