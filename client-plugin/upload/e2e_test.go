package upload_test

import (
	"bytes"
	"client-plugin/api"
	"client-plugin/upload"
	"client-plugin/upload/base"
	"client-plugin/util"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// newReceiver starts a chunk receiver: the real api handlers for the
// multipart (direct) path, plus a raw-body endpoint for the redirect path.
func newReceiver(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	dir := t.TempDir()
	api.LocalBaseDir = dir
	logger := testLogger()

	r := gin.New()
	r.POST("/api/v1/chunk/upload", api.ChunkUploadHandler(logger))
	r.POST("/api/v1/chunk/merge", api.ChunkMergeHandler(logger))
	r.POST("/raw/upload", func(c *gin.Context) {
		name := c.GetHeader(util.HeaderChunkName)
		if name == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "missing chunk name"})
			return
		}
		data, err := io.ReadAll(c.Request.Body)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0644); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"message": "ok"})
	})

	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return srv, dir
}

func writeSource(t *testing.T, dir, name string, size int) []byte {
	t.Helper()
	data := make([]byte, size)
	for i := range data {
		data[i] = byte(i % 251)
	}
	if err := os.WriteFile(filepath.Join(dir, name), data, 0644); err != nil {
		t.Fatal(err)
	}
	return data
}

func assertReceived(t *testing.T, recvDir, name string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(filepath.Join(recvDir, name))
	if err != nil {
		t.Fatalf("merged file missing: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("merged content mismatch: got %d bytes, want %d bytes", len(got), len(want))
	}
}

// TestRunChunkedUploadDirectE2E: local disk -> remote-disk receiver via the direct
// (multipart) path, single chunk, merge renames the part to the final file.
func TestRunChunkedUploadDirectE2E(t *testing.T) {
	logger := testLogger()
	srv, recvDir := newReceiver(t)
	srcDir := t.TempDir()
	want := writeSource(t, srcDir, "src.bin", 300*1024)

	us := base.UploadStruct{
		File:   base.File{FileName: "src.bin", NewFileName: "dst.bin"},
		Proxy:  base.Proxy{LocalDir: srcDir},
		Source: base.StorageEndpoint{Type: util.LocalDisk},
		Dest: base.StorageEndpoint{Type: util.RemoteDisk, Params: base.Chunk{
			Upload: srv.URL + "/api/v1/chunk/upload",
			Merge:  srv.URL + "/api/v1/chunk/merge",
		}},
	}

	if err := upload.RunChunkedUpload(true, 0, us, upload.DirectUpload, upload.RoutingInfo{}, false, "e2e", logger); err != nil {
		t.Fatalf("direct upload failed: %v", err)
	}
	assertReceived(t, recvDir, "dst.bin", want)
}

// TestRunChunkedUploadRedirectE2E: 65MB file -> 2 chunks (64MB + 1MB) uploaded via
// the redirect path (raw body + hops host rewrite), then merged in order.
func TestRunChunkedUploadRedirectE2E(t *testing.T) {
	logger := testLogger()
	srv, recvDir := newReceiver(t)
	srcDir := t.TempDir()
	want := writeSource(t, srcDir, "big.bin", 65*(1<<20))

	hops := strings.TrimPrefix(srv.URL, "http://")
	us := base.UploadStruct{
		File:   base.File{FileName: "big.bin", NewFileName: "big-dst.bin"},
		Proxy:  base.Proxy{LocalDir: srcDir},
		Source: base.StorageEndpoint{Type: util.LocalDisk},
		Dest: base.StorageEndpoint{Type: util.RemoteDisk, Params: base.Chunk{
			Upload: "http://placeholder/raw/upload", // host replaced by first hop
			Merge:  srv.URL + "/api/v1/chunk/merge",
		}},
	}
	routing := upload.RoutingInfo{Routing: []upload.PathInfo{{Hops: hops, Rate: 1000}}}

	if err := upload.RunChunkedUpload(false, 0, us, upload.ProxyUpload, routing, false, "e2e", logger); err != nil {
		t.Fatalf("redirect upload failed: %v", err)
	}
	assertReceived(t, recvDir, "big-dst.bin", want)
}

func TestRunChunkedUploadMissingSource(t *testing.T) {
	logger := testLogger()
	us := base.UploadStruct{
		File:   base.File{FileName: "missing.bin", NewFileName: "dst.bin"},
		Proxy:  base.Proxy{LocalDir: t.TempDir()},
		Source: base.StorageEndpoint{Type: util.LocalDisk},
	}
	err := upload.RunChunkedUpload(true, 0, us, upload.DirectUpload, upload.RoutingInfo{}, false, "e2e", logger)
	if !errors.Is(err, upload.ErrFileSizeFailed) {
		t.Fatalf("err = %v, want ErrFileSizeFailed", err)
	}
}

func TestRunChunkedUploadUnsupportedSource(t *testing.T) {
	logger := testLogger()
	us := base.UploadStruct{
		File:   base.File{FileName: "x", NewFileName: "y"},
		Source: base.StorageEndpoint{Type: "bogus-type"},
	}
	err := upload.RunChunkedUpload(true, 0, us, upload.DirectUpload, upload.RoutingInfo{}, false, "e2e", logger)
	if !errors.Is(err, upload.ErrInterfaceNotImplemented) {
		t.Fatalf("err = %v, want ErrInterfaceNotImplemented", err)
	}
}
