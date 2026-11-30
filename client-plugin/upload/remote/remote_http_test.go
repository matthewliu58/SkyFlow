package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"client-plugin/util"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// ---------------- upload.go (raw HTTP via first hop) ----------------

func TestUploadFileProxy(t *testing.T) {
	type captured struct {
		method string
		path   string
		hops   string
		name   string
		body   []byte
	}
	got := make(chan captured, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got <- captured{r.Method, r.URL.Path, r.Header.Get(util.HeaderXHops),
			r.Header.Get(util.HeaderFileName), body}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	hops := strings.TrimPrefix(srv.URL, "http://")

	for _, inMemory := range []bool{true, false} {
		name := "disk"
		if inMemory {
			name = "memory"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			data := bytes.Repeat([]byte("rd"), 500)
			if !inMemory {
				if err := os.WriteFile(filepath.Join(dir, "obj.bin"), data, 0644); err != nil {
					t.Fatal(err)
				}
			}
			u := NewUpload(dir, srv.URL+"/api/v1/proxy/upload", "t", testLogger())
			var reader io.ReadCloser
			if inMemory {
				reader = io.NopCloser(bytes.NewReader(data))
			}
			err := u.UploadFile(context.Background(), "obj.bin", int64(len(data)), hops,
				nil, reader, inMemory, "t", testLogger())
			if err != nil {
				t.Fatalf("UploadFile: %v", err)
			}
			c := <-got
			if c.method != http.MethodPost || c.path != "/api/v1/proxy/upload" {
				t.Errorf("request = %s %s", c.method, c.path)
			}
			if c.hops != hops || c.name != "obj.bin" {
				t.Errorf("headers hops=%q name=%q", c.hops, c.name)
			}
			if !bytes.Equal(c.body, data) {
				t.Errorf("body mismatch: got %d bytes, want %d", len(c.body), len(data))
			}
		})
	}
}

func TestUploadFileProxyErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, "boom")
	}))
	t.Cleanup(srv.Close)
	hops := strings.TrimPrefix(srv.URL, "http://")
	logger := testLogger()
	u := NewUpload(t.TempDir(), srv.URL+"/upload", "t", logger)

	err := u.UploadFile(context.Background(), "obj", 3, hops, nil,
		io.NopCloser(strings.NewReader("abc")), true, "t", logger)
	if err == nil || !strings.Contains(err.Error(), "upload failed: 500 boom") {
		t.Fatalf("expected 500 error, got: %v", err)
	}

	if err := u.UploadFile(context.Background(), "obj", 0, "", nil, nil, true, "t", logger); err == nil {
		t.Fatal("expected empty-hops error")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := u.UploadFile(ctx, "obj", 0, hops, nil, nil, true, "t", logger); err == nil {
		t.Fatal("expected canceled error")
	}

	if err := u.UploadFile(context.Background(), "obj", 0, hops, nil, nil, true, "t", logger); err == nil {
		t.Fatal("expected nil-reader error")
	}

	if err := u.UploadFile(context.Background(), "missing", 0, hops, nil, nil, false, "t", logger); err == nil {
		t.Fatal("expected missing-file error")
	}
}

// ---------------- compose.go ----------------

func TestComposeFileSuccess(t *testing.T) {
	type captured struct {
		method string
		name   string
		req    util.ChunkMergeRequest
	}
	got := make(chan captured, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req util.ChunkMergeRequest
		_ = json.Unmarshal(body, &req)
		got <- captured{r.Method, r.Header.Get(util.HeaderFileName), req}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"code":0}`)
	}))
	t.Cleanup(srv.Close)

	c := NewCompose(srv.URL+"/api/v1/chunk/merge", true, "t", testLogger())
	err := c.ComposeFile(context.Background(), "f.bin", []string{"f.part.0", "f.part.1"}, "t", testLogger())
	if err != nil {
		t.Fatalf("ComposeFile: %v", err)
	}
	cp := <-got
	if cp.method != http.MethodPost || cp.name != "f.bin" {
		t.Errorf("request method=%s name=%s", cp.method, cp.name)
	}
	if cp.req.FinalFileName != "f.bin" || len(cp.req.ChunkNames) != 2 || !cp.req.DeleteChunks {
		t.Errorf("merge request = %+v", cp.req)
	}
}

func TestComposeFileErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, "merge exploded")
	}))
	t.Cleanup(srv.Close)
	logger := testLogger()

	// Regression: non-2xx must be reported as an error, not swallowed.
	c := NewCompose(srv.URL+"/merge", false, "t", logger)
	err := c.ComposeFile(context.Background(), "f.bin", []string{"p0"}, "t", logger)
	if err == nil || !strings.Contains(err.Error(), "merge failed: 500 merge exploded") {
		t.Fatalf("expected 500 error, got: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.ComposeFile(ctx, "f.bin", nil, "t", logger); err == nil {
		t.Fatal("expected canceled error")
	}

	bad := NewCompose("http://127.0.0.1:1/merge", false, "t", logger)
	if err := bad.ComposeFile(context.Background(), "f.bin", nil, "t", logger); err == nil {
		t.Fatal("expected connection error")
	}
}
