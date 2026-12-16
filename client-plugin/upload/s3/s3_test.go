package s3

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// fakeS3 is an in-memory, path-style S3-compatible endpoint supporting
// PutObject / GetObject (with Range) / HeadObject / CopyObject / DeleteObject,
// plus the multipart calls used by server-side compose:
// CreateMultipartUpload / UploadPart(COG) / CompleteMultipartUpload / Abort.
type fakeS3 struct {
	mu      sync.Mutex
	objects map[string][]byte
	uploads map[string]*fakeUpload
	aborted []string
	nextID  int
	// rejectCopyPart makes UploadPartCopy answer 501, simulating a backend
	// without server-side part copy (exercises the auto-mode fallback).
	rejectCopyPart bool
	copyPartCalls  int
	// failCreateUpload makes CreateMultipartUpload answer 500, exercising the
	// generic-error fallback path.
	failCreateUpload bool
	// onCopyPart runs inside an UploadPartCopy before it is answered, so a test
	// can cancel the caller's context mid-compose. It is called with f.mu held,
	// so it must not touch the fake itself.
	onCopyPart func()
	// copyPartDelay returns how long an UploadPartCopy of partNumber sleeps
	// before the fake answers it, so a test can force parts to finish out of
	// order. The sleep runs before f.mu is taken, hence the atomic value.
	copyPartDelay atomic.Value // func(partNumber int32) time.Duration
}

type fakeUpload struct {
	key   string
	parts map[int32][]byte
}

const s3Namespace = `xmlns="http://s3.amazonaws.com/doc/2006-03-01/"`

func (f *fakeS3) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimPrefix(r.URL.Path, "/bkt/")
		query := r.URL.Query()
		// A late UploadPartCopy lets a test reorder completions. This runs
		// before f.mu: the fake handles one request at a time, so sleeping
		// under the lock would stall every other part instead of delaying one.
		if r.Method == http.MethodPut && r.Header.Get("X-Amz-Copy-Source") != "" {
			if fn, _ := f.copyPartDelay.Load().(func(int32) time.Duration); fn != nil {
				if n, convErr := strconv.Atoi(query.Get("partNumber")); convErr == nil {
					time.Sleep(fn(int32(n)))
				}
			}
		}
		f.mu.Lock()
		defer f.mu.Unlock()

		switch r.Method {
		case http.MethodPost:
			// CreateMultipartUpload: POST /bkt/key?uploads
			if _, ok := query["uploads"]; ok {
				if f.failCreateUpload {
					w.WriteHeader(http.StatusInternalServerError)
					fmt.Fprintf(w, `<Error><Code>InternalError</Code><Message>boom</Message></Error>`)
					return
				}
				f.nextID++
				id := fmt.Sprintf("upload-%d", f.nextID)
				if f.uploads == nil {
					f.uploads = map[string]*fakeUpload{}
				}
				f.uploads[id] = &fakeUpload{key: key, parts: map[int32][]byte{}}
				w.Header().Set("Content-Type", "application/xml")
				fmt.Fprintf(w, `<InitiateMultipartUploadResult %s><Bucket>bkt</Bucket><Key>%s</Key><UploadId>%s</UploadId></InitiateMultipartUploadResult>`, s3Namespace, key, id)
				return
			}
			// CompleteMultipartUpload: POST /bkt/key?uploadId=...
			if id := query.Get("uploadId"); id != "" {
				up, ok := f.uploads[id]
				if !ok {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				// Real S3 reads the parts list from the request body and rejects
				// anything that is not sorted by ascending part number with
				// InvalidPartOrder. The fake does the same: a client that
				// completes out of order must not silently produce a merged
				// object in the wrong order, otherwise the ordering regression
				// test would pass on a broken implementation.
				var req struct {
					Parts []struct {
						PartNumber int32 `xml:"PartNumber"`
					} `xml:"Part"`
				}
				body, _ := io.ReadAll(r.Body)
				if xmlErr := xml.Unmarshal(body, &req); xmlErr != nil || len(req.Parts) == 0 {
					w.WriteHeader(http.StatusBadRequest)
					fmt.Fprint(w, `<Error><Code>MalformedXML</Code><Message>bad complete body</Message></Error>`)
					return
				}
				var merged []byte
				prev := int32(0)
				for _, p := range req.Parts {
					if p.PartNumber <= prev {
						w.WriteHeader(http.StatusBadRequest)
						fmt.Fprint(w, `<Error><Code>InvalidPartOrder</Code><Message>parts must be in ascending order</Message></Error>`)
						return
					}
					prev = p.PartNumber
					data, exists := up.parts[p.PartNumber]
					if !exists {
						w.WriteHeader(http.StatusBadRequest)
						fmt.Fprint(w, `<Error><Code>InvalidPart</Code><Message>part was never uploaded</Message></Error>`)
						return
					}
					merged = append(merged, data...)
				}
				f.objects[up.key] = merged
				delete(f.uploads, id)
				w.Header().Set("Content-Type", "application/xml")
				fmt.Fprintf(w, `<CompleteMultipartUploadResult %s><Bucket>bkt</Bucket><Key>%s</Key><ETag>"etag"</ETag></CompleteMultipartUploadResult>`, s3Namespace, up.key)
				return
			}
			w.WriteHeader(http.StatusMethodNotAllowed)
		case http.MethodPut:
			// UploadPart / UploadPartCopy: PUT /bkt/key?partNumber=N&uploadId=...
			if id := query.Get("uploadId"); id != "" {
				up, ok := f.uploads[id]
				if !ok {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				n, _ := strconv.Atoi(query.Get("partNumber"))
				partNumber := int32(n)
				if src := r.Header.Get("X-Amz-Copy-Source"); src != "" {
					f.copyPartCalls++
					if f.onCopyPart != nil {
						f.onCopyPart()
					}
					if f.rejectCopyPart {
						w.WriteHeader(http.StatusNotImplemented)
						fmt.Fprintf(w, `<Error><Code>NotImplemented</Code><Message>UploadPartCopy is not supported</Message></Error>`)
						return
					}
					srcKey := strings.TrimPrefix(src, "/bkt/")
					if decoded, decErr := url.PathUnescape(srcKey); decErr == nil {
						srcKey = decoded
					}
					data, found := f.objects[srcKey]
					if !found {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					up.parts[partNumber] = append([]byte(nil), data...)
					w.Header().Set("Content-Type", "application/xml")
					fmt.Fprintf(w, `<CopyPartResult %s><ETag>"part-etag-%d"</ETag></CopyPartResult>`, s3Namespace, partNumber)
					return
				}
				body, _ := io.ReadAll(r.Body)
				up.parts[partNumber] = body
				w.Header().Set("ETag", fmt.Sprintf(`"part-etag-%d"`, partNumber))
				w.WriteHeader(http.StatusOK)
				return
			}
			if src := r.Header.Get("X-Amz-Copy-Source"); src != "" {
				srcKey := strings.TrimPrefix(src, "/bkt/")
				data, ok := f.objects[srcKey]
				if !ok {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				f.objects[key] = append([]byte(nil), data...)
				w.Header().Set("Content-Type", "application/xml")
				_, _ = io.WriteString(w, `<CopyObjectResult><ETag>"etag"</ETag></CopyObjectResult>`)
				return
			}
			body, _ := io.ReadAll(r.Body)
			f.objects[key] = body
			w.Header().Set("ETag", `"etag"`)
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			data, ok := f.objects[key]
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
				w.Header().Set("Content-Length", strconv.Itoa(int(end-start+1)))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(data[start : end+1])
				return
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data)
		case http.MethodHead:
			data, ok := f.objects[key]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			w.WriteHeader(http.StatusOK)
		case http.MethodDelete:
			// AbortMultipartUpload: DELETE /bkt/key?uploadId=...
			if id := query.Get("uploadId"); id != "" {
				f.aborted = append(f.aborted, id)
				delete(f.uploads, id)
				w.WriteHeader(http.StatusNoContent)
				return
			}
			delete(f.objects, key)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	})
}

func (f *fakeS3) get(key string) ([]byte, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, ok := f.objects[key]
	return d, ok
}

func newFakeS3Server(t *testing.T, initial map[string][]byte) (*httptest.Server, *fakeS3) {
	t.Helper()
	f := &fakeS3{objects: map[string][]byte{}, uploads: map[string]*fakeUpload{}}
	for k, v := range initial {
		f.objects[k] = v
	}
	srv := httptest.NewServer(f.handler())
	t.Cleanup(srv.Close)
	return srv, f
}

func (f *fakeS3) setRejectCopyPart(reject bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rejectCopyPart = reject
}

func (f *fakeS3) setFailCreateUpload(fail bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failCreateUpload = fail
}

func (f *fakeS3) setOnCopyPart(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.onCopyPart = fn
}

func (f *fakeS3) setCopyPartDelay(fn func(partNumber int32) time.Duration) {
	f.copyPartDelay.Store(fn)
}

func (f *fakeS3) stats() (copyPartCalls, openUploads int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.copyPartCalls, len(f.uploads)
}

func (f *fakeS3) abortedIDs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.aborted...)
}

// ---------------- upload.go (proxy mode, raw HTTP via first hop) ----------------

func TestUploadFileProxy(t *testing.T) {
	type captured struct {
		method string
		path   string
		auth   string
		body   []byte
	}
	got := make(chan captured, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got <- captured{r.Method, r.URL.Path, r.Header.Get("Authorization"), body}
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
			data := bytes.Repeat([]byte("s3"), 500)
			if !inMemory {
				if err := os.WriteFile(filepath.Join(dir, "obj.bin"), data, 0644); err != nil {
					t.Fatal(err)
				}
			}
			u := NewUpload(dir, "bkt", "us-east-1", "ak", "sk", "", true, "t", testLogger())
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
			if c.method != http.MethodPut || c.path != "/bkt/obj.bin" {
				t.Errorf("request = %s %s", c.method, c.path)
			}
			if !strings.HasPrefix(c.auth, "AWS4-HMAC-SHA256 Credential=ak/") {
				t.Errorf("auth = %q", c.auth)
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
	}))
	t.Cleanup(srv.Close)
	hops := strings.TrimPrefix(srv.URL, "http://")
	logger := testLogger()
	u := NewUpload(t.TempDir(), "bkt", "us-east-1", "ak", "sk", "", true, "t", logger)

	err := u.UploadFile(context.Background(), "obj", 3, hops, nil,
		io.NopCloser(strings.NewReader("abc")), true, "t", logger)
	if err == nil || !strings.Contains(err.Error(), "upload fail 500") {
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

	if err := u.UploadFile(context.Background(), "missing", 0, hops, nil, nil, false, "t", logger); err == nil {
		t.Fatal("expected missing-file error")
	}
}

func TestSignatureHelpers(t *testing.T) {
	// Deterministic HMAC chain: same inputs must give same key.
	k1 := getSignatureKey("secret", "20261130", "us-east-1", "s3")
	k2 := getSignatureKey("secret", "20261130", "us-east-1", "s3")
	if !bytes.Equal(k1, k2) || len(k1) != 32 {
		t.Fatal("signing key not deterministic or wrong length")
	}
	if bytes.Equal(k1, getSignatureKey("other", "20261130", "us-east-1", "s3")) {
		t.Fatal("different secret must give different key")
	}
	// SHA256 of empty string (well-known vector).
	if sha256Hex("") != "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" {
		t.Fatal("sha256Hex mismatch")
	}
}

// ---------------- get-size.go ----------------

func TestGetFileSize(t *testing.T) {
	srv, _ := newFakeS3Server(t, map[string][]byte{"obj.bin": bytes.Repeat([]byte("x"), 4096)})
	logger := testLogger()
	gs := NewGetSize("bkt", "us-east-1", "ak", "sk", srv.URL, true, "t", logger)

	size, err := gs.GetFileSize(context.Background(), "obj.bin", "t", logger)
	if err != nil || size != 4096 {
		t.Fatalf("size=%d err=%v, want 4096/nil", size, err)
	}

	_, err = gs.GetFileSize(context.Background(), "missing.bin", "t", logger)
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected not-found error, got: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := gs.GetFileSize(ctx, "obj.bin", "t", logger); err == nil {
		t.Fatal("expected canceled error")
	}
}

func TestFormatBytes(t *testing.T) {
	cases := []struct {
		in   int64
		want string
	}{
		{0, "0 B"}, {1023, "1023 B"}, {1024, "1.0 KB"}, {1536, "1.5 KB"},
		{1 << 20, "1.0 MB"}, {1 << 30, "1.0 GB"}, {1 << 40, "1.0 TB"},
	}
	for _, c := range cases {
		if got := formatBytes(c.in); got != c.want {
			t.Errorf("formatBytes(%d) = %q, want %q", c.in, got, c.want)
		}
	}
}

// ---------------- download.go ----------------

func TestDownloadFileMemory(t *testing.T) {
	data := []byte("0123456789")
	srv, _ := newFakeS3Server(t, map[string][]byte{"obj.bin": data})
	logger := testLogger()
	d := NewDownload(t.TempDir(), "bkt", "us-east-1", "ak", "sk", srv.URL, true, "t", logger)

	rc, err := d.DownloadFile(context.Background(), "obj.bin", "", 0, 0, "", true, "t", logger)
	if err != nil {
		t.Fatalf("DownloadFile: %v", err)
	}
	got, _ := io.ReadAll(rc)
	if !bytes.Equal(got, data) {
		t.Fatalf("full read mismatch: %q", got)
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

func TestDownloadFileDisk(t *testing.T) {
	data := []byte("disk-mode-content")
	srv, _ := newFakeS3Server(t, map[string][]byte{"obj.bin": data})
	dir := t.TempDir()
	logger := testLogger()
	d := NewDownload(dir, "bkt", "us-east-1", "ak", "sk", srv.URL, true, "t", logger)

	rc, err := d.DownloadFile(context.Background(), "obj.bin", "local.bin", 0, 0, "", false, "t", logger)
	if err != nil {
		t.Fatalf("DownloadFile: %v", err)
	}
	defer rc.Close()
	got, _ := io.ReadAll(rc)
	if !bytes.Equal(got, data) {
		t.Fatalf("disk read mismatch: %q", got)
	}
	onDisk, err := os.ReadFile(filepath.Join(dir, "local.bin"))
	if err != nil || !bytes.Equal(onDisk, data) {
		t.Fatalf("local file mismatch: %v", err)
	}
}

func TestDownloadFileErrors(t *testing.T) {
	srv, _ := newFakeS3Server(t, nil)
	logger := testLogger()
	d := NewDownload(t.TempDir(), "bkt", "us-east-1", "ak", "sk", srv.URL, true, "t", logger)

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
	srv, f := newFakeS3Server(t, map[string][]byte{"final.bin": []byte("data")})
	logger := testLogger()
	c := NewCompose("bkt", "us-east-1", "ak", "sk", srv.URL, true, "t", logger)

	if err := c.ComposeFile(context.Background(), "final.bin", []string{"final.bin"}, "t", logger); err != nil {
		t.Fatalf("ComposeFile: %v", err)
	}
	if d, ok := f.get("final.bin"); !ok || string(d) != "data" {
		t.Fatal("object must be untouched")
	}
}

func TestComposeFileSingleRename(t *testing.T) {
	srv, f := newFakeS3Server(t, map[string][]byte{"part.bin": []byte("payload")})
	logger := testLogger()
	c := NewCompose("bkt", "us-east-1", "ak", "sk", srv.URL, true, "t", logger)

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
	srv, f := newFakeS3Server(t, map[string][]byte{
		"f.part.0": []byte("AAAA"),
		"f.part.1": []byte("BBBB"),
		"f.part.2": []byte("CCCC"),
	})
	logger := testLogger()
	c := NewCompose("bkt", "us-east-1", "ak", "sk", srv.URL, true, "t", logger)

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
	// Temp compose object must be cleaned up too.
	if _, ok := f.get("f.bin.compose.0.0"); ok {
		t.Error("temp object should be deleted")
	}
}

func TestComposeFileErrors(t *testing.T) {
	srv, _ := newFakeS3Server(t, nil)
	logger := testLogger()
	c := NewCompose("bkt", "us-east-1", "ak", "sk", srv.URL, true, "t", logger)

	// Missing part: download inside merge must fail.
	err := c.ComposeFile(context.Background(), "f.bin", []string{"p0", "p1"}, "t", logger)
	if err == nil || !strings.Contains(err.Error(), "download part") {
		t.Fatalf("expected download-part error, got: %v", err)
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
