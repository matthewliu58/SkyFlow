package gcs

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// fakeGCS emulates the GCS JSON API (attrs / media download / compose /
// copy / rewrite / delete) plus the XML API read path (GET /{bucket}/{object}),
// which storage v1.58 uses for NewRangeReader, behind STORAGE_EMULATOR_HOST.
type fakeGCS struct {
	mu      sync.Mutex
	objects map[string][]byte
}

func (f *fakeGCS) attrs(name string) map[string]interface{} {
	return map[string]interface{}{
		"bucket": "bkt",
		"name":   name,
		"size":   strconv.Itoa(len(f.objects[name])),
	}
}

func (f *fakeGCS) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")

		// XML API read path used by NewRangeReader: GET/HEAD /{bucket}/{object}.
		if strings.HasPrefix(r.URL.Path, "/bkt/") {
			name := strings.TrimPrefix(r.URL.Path, "/bkt/")
			data, ok := f.objects[name]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Accept-Ranges", "bytes")
			if r.Method == http.MethodHead {
				w.Header().Set("Content-Length", strconv.Itoa(len(data)))
				w.WriteHeader(http.StatusOK)
				return
			}
			if rng := r.Header.Get("Range"); rng != "" {
				var start, end int64
				end = int64(len(data)) - 1
				fmt.Sscanf(rng, "bytes=%d-%d", &start, &end) // open-ended "bytes=N-" keeps end
				if end >= int64(len(data)) || end < start {
					end = int64(len(data)) - 1
				}
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
				w.Header().Set("Content-Length", strconv.Itoa(int(end-start+1)))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(data[start : end+1])
				return
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data)
			return
		}

		// Media download endpoint.
		if strings.HasPrefix(r.URL.Path, "/download/storage/v1/b/bkt/o/") {
			name := strings.TrimPrefix(r.URL.Path, "/download/storage/v1/b/bkt/o/")
			data, ok := f.objects[name]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if rng := r.Header.Get("Range"); rng != "" {
				var start, end int64
				fmt.Sscanf(rng, "bytes=%d-%d", &start, &end)
				if end >= int64(len(data)) {
					end = int64(len(data)) - 1
				}
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(data[start : end+1])
				return
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data)
			return
		}

		if !strings.HasPrefix(r.URL.Path, "/storage/v1/b/bkt/o/") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		rest := strings.TrimPrefix(r.URL.Path, "/storage/v1/b/bkt/o/")

		switch {
		case r.Method == http.MethodDelete:
			delete(f.objects, rest)
			w.WriteHeader(http.StatusOK)
		case strings.HasSuffix(rest, "/compose"):
			dest := strings.TrimSuffix(rest, "/compose")
			var req struct {
				SourceObjects []struct {
					Name string `json:"name"`
				} `json:"sourceObjects"`
			}
			body, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(body, &req)
			var merged []byte
			for _, src := range req.SourceObjects {
				data, ok := f.objects[src.Name]
				if !ok {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				merged = append(merged, data...)
			}
			f.objects[dest] = merged
			_ = json.NewEncoder(w).Encode(f.attrs(dest))
		case strings.Contains(rest, "/copyTo/b/bkt/o/"):
			parts := strings.SplitN(rest, "/copyTo/b/bkt/o/", 2)
			data, ok := f.objects[parts[0]]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			f.objects[parts[1]] = append([]byte(nil), data...)
			_ = json.NewEncoder(w).Encode(f.attrs(parts[1]))
		case strings.Contains(rest, "/rewriteTo/b/bkt/o/"):
			parts := strings.SplitN(rest, "/rewriteTo/b/bkt/o/", 2)
			data, ok := f.objects[parts[0]]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			f.objects[parts[1]] = append([]byte(nil), data...)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"done":     true,
				"resource": f.attrs(parts[1]),
			})
		case r.Method == http.MethodGet:
			if _, ok := f.objects[rest]; !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(f.attrs(rest))
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	})
}

func (f *fakeGCS) get(name string) ([]byte, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, ok := f.objects[name]
	return d, ok
}

func newFakeGCSServer(t *testing.T, initial map[string][]byte) (*httptest.Server, *fakeGCS) {
	t.Helper()
	f := &fakeGCS{objects: map[string][]byte{}}
	for k, v := range initial {
		f.objects[k] = v
	}
	srv := httptest.NewServer(f.handler())
	t.Cleanup(srv.Close)
	t.Setenv("STORAGE_EMULATOR_HOST", strings.TrimPrefix(srv.URL, "http://"))
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
	return srv, f
}

// ---------------- get-size.go ----------------

func TestGetFileSizeEmulator(t *testing.T) {
	_, _ = newFakeGCSServer(t, map[string][]byte{"obj.bin": bytes.Repeat([]byte("x"), 2048)})
	logger := testLogger()
	gs := NewGetSize("bkt", "", "t", logger)

	size, err := gs.GetFileSize(context.Background(), "obj.bin", "t", logger)
	if err != nil || size != 2048 {
		t.Fatalf("size=%d err=%v, want 2048/nil", size, err)
	}

	_, err = gs.GetFileSize(context.Background(), "missing.bin", "t", logger)
	if err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("expected not-exist error, got: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := gs.GetFileSize(ctx, "obj.bin", "t", logger); err == nil {
		t.Fatal("expected canceled error")
	}
}

func TestFormatBytesGCS(t *testing.T) {
	cases := []struct {
		in   int64
		want string
	}{
		{0, "0 B"}, {1024, "1.0 KB"}, {3 << 20, "3.0 MB"}, {2 << 30, "2.0 GB"},
	}
	for _, c := range cases {
		if got := formatBytes(c.in); got != c.want {
			t.Errorf("formatBytes(%d) = %q, want %q", c.in, got, c.want)
		}
	}
}

// ---------------- download.go ----------------

func TestDownloadFileMemoryEmulator(t *testing.T) {
	data := []byte("0123456789")
	_, _ = newFakeGCSServer(t, map[string][]byte{"obj.bin": data})
	logger := testLogger()
	d := NewDownload(t.TempDir(), "bkt", "", "t", logger)

	rc, err := d.DownloadFile(context.Background(), "obj.bin", "", 0, 0, "", true, "t", logger)
	if err != nil {
		t.Fatalf("DownloadFile: %v", err)
	}
	got, _ := io.ReadAll(rc)
	if !bytes.Equal(got, data) {
		t.Fatalf("full read = %q", got)
	}
	if err := rc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	rc, err = d.DownloadFile(context.Background(), "obj.bin", "", 2, 3, "", true, "t", logger)
	if err != nil {
		t.Fatalf("range DownloadFile: %v", err)
	}
	got, _ = io.ReadAll(rc)
	rc.Close()
	if string(got) != "234" {
		t.Fatalf("range read = %q, want 234", got)
	}
}

func TestDownloadFileDiskEmulator(t *testing.T) {
	data := []byte("gcs-disk-content")
	_, _ = newFakeGCSServer(t, map[string][]byte{"obj.bin": data})
	dir := t.TempDir()
	logger := testLogger()
	d := NewDownload(dir, "bkt", "", "t", logger)

	rc, err := d.DownloadFile(context.Background(), "obj.bin", "local.bin", 0, 0, "", false, "t", logger)
	if err != nil {
		t.Fatalf("DownloadFile: %v", err)
	}
	defer rc.Close()
	got, _ := io.ReadAll(rc)
	if !bytes.Equal(got, data) {
		t.Fatalf("disk read = %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "local.bin")); err != nil {
		t.Fatalf("local file missing: %v", err)
	}
}

func TestDownloadFileErrorsEmulator(t *testing.T) {
	_, _ = newFakeGCSServer(t, nil)
	logger := testLogger()
	d := NewDownload(t.TempDir(), "bkt", "", "t", logger)

	if _, err := d.DownloadFile(context.Background(), "missing.bin", "", 0, 0, "", true, "t", logger); err == nil {
		t.Fatal("expected not-found error")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := d.DownloadFile(ctx, "obj.bin", "", 0, 0, "", true, "t", logger); err == nil {
		t.Fatal("expected canceled error")
	}
}

// ---------------- compose.go ----------------

func TestComposeFileSingleSameName(t *testing.T) {
	_, f := newFakeGCSServer(t, map[string][]byte{"final.bin": []byte("data")})
	logger := testLogger()
	c := NewCompose("bkt", "", "t", logger)

	if err := c.ComposeFile(context.Background(), "final.bin", []string{"final.bin"}, "t", logger); err != nil {
		t.Fatalf("ComposeFile: %v", err)
	}
	if d, ok := f.get("final.bin"); !ok || string(d) != "data" {
		t.Fatal("object must be untouched")
	}
}

func TestComposeFileSingleRename(t *testing.T) {
	_, f := newFakeGCSServer(t, map[string][]byte{"part.bin": []byte("payload")})
	logger := testLogger()
	c := NewCompose("bkt", "", "t", logger)

	if err := c.ComposeFile(context.Background(), "final.bin", []string{"part.bin"}, "t", logger); err != nil {
		t.Fatalf("ComposeFile: %v", err)
	}
	if d, ok := f.get("final.bin"); !ok || string(d) != "payload" {
		t.Fatal("final object missing or wrong")
	}
	if _, ok := f.get("part.bin"); ok {
		t.Fatal("source part should be deleted")
	}
}

func TestComposeFileMultiParts(t *testing.T) {
	_, f := newFakeGCSServer(t, map[string][]byte{
		"f.part.0": []byte("AAAA"),
		"f.part.1": []byte("BBBB"),
		"f.part.2": []byte("CCCC"),
	})
	logger := testLogger()
	c := NewCompose("bkt", "", "t", logger)

	parts := []string{"f.part.0", "f.part.1", "f.part.2"}
	if err := c.ComposeFile(context.Background(), "f.bin", parts, "t", logger); err != nil {
		t.Fatalf("ComposeFile: %v", err)
	}
	if d, ok := f.get("f.bin"); !ok || string(d) != "AAAABBBBCCCC" {
		t.Fatalf("composed content = %q, want AAAABBBBCCCC", d)
	}
	for _, p := range parts {
		if _, ok := f.get(p); ok {
			t.Errorf("part %s should be deleted", p)
		}
	}
	if _, ok := f.get("f.bin.compose.0.0"); ok {
		t.Error("temp object should be deleted")
	}
}

func TestComposeFileErrors(t *testing.T) {
	_, _ = newFakeGCSServer(t, nil)
	logger := testLogger()
	c := NewCompose("bkt", "", "t", logger)

	// Missing source: compose must fail.
	err := c.ComposeFile(context.Background(), "f.bin", []string{"p0", "p1"}, "t", logger)
	if err == nil || !strings.Contains(err.Error(), "compose temp object") {
		t.Fatalf("expected compose error, got: %v", err)
	}

	// Single rename with missing source: copy must fail.
	err = c.ComposeFile(context.Background(), "f.bin", []string{"missing"}, "t", logger)
	if err == nil || !strings.Contains(err.Error(), "copy single file failed") {
		t.Fatalf("expected copy error, got: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.ComposeFile(ctx, "f.bin", []string{"p0"}, "t", logger); err == nil {
		t.Fatal("expected canceled error")
	}
}
