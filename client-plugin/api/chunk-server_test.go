package api

import (
	"bytes"
	"client-plugin/util"
	"encoding/json"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/gin-gonic/gin"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func setupRouter(t *testing.T) (*gin.Engine, string) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	dir := t.TempDir()
	LocalBaseDir = dir
	logger := testLogger()
	r := gin.New()
	r.POST("/api/v1/chunk/upload", ChunkUploadHandler(logger))
	r.POST("/api/v1/chunk/merge", ChunkMergeHandler(logger))
	return r, dir
}

func doUpload(t *testing.T, r *gin.Engine, finalName, chunkName string, content []byte, withFile bool) *httptest.ResponseRecorder {
	t.Helper()
	body := &bytes.Buffer{}
	contentType := ""
	if withFile {
		mw := multipart.NewWriter(body)
		fw, err := mw.CreateFormFile("file", chunkName)
		if err != nil {
			t.Fatal(err)
		}
		fw.Write(content)
		mw.Close()
		contentType = mw.FormDataContentType()
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/chunk/upload", body)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if finalName != "" {
		req.Header.Set(util.HeaderFileName, finalName)
	}
	if chunkName != "" {
		req.Header.Set(util.HeaderChunkName, chunkName)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestChunkUploadHandler(t *testing.T) {
	r, dir := setupRouter(t)

	t.Run("success", func(t *testing.T) {
		w := doUpload(t, r, "final.bin", "final.bin.part.00000", []byte("hello"), true)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
		}
		got, err := os.ReadFile(filepath.Join(dir, "final.bin.part.00000"))
		if err != nil || string(got) != "hello" {
			t.Fatalf("saved chunk = %q, err = %v", got, err)
		}
	})

	t.Run("missing headers", func(t *testing.T) {
		w := doUpload(t, r, "", "", []byte("x"), true)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", w.Code)
		}
	})

	t.Run("missing file", func(t *testing.T) {
		w := doUpload(t, r, "final.bin", "c0", nil, false)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", w.Code)
		}
	})
}

func doMerge(t *testing.T, r *gin.Engine, headerName string, reqBody interface{}) *httptest.ResponseRecorder {
	t.Helper()
	b, _ := json.Marshal(reqBody)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/chunk/merge", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	if headerName != "" {
		req.Header.Set(util.HeaderFileName, headerName)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestChunkMergeHandler(t *testing.T) {
	t.Run("multi chunk ordered merge with cleanup", func(t *testing.T) {
		r, dir := setupRouter(t)
		os.WriteFile(filepath.Join(dir, "c1"), []byte("AAA"), 0644)
		os.WriteFile(filepath.Join(dir, "c2"), []byte("BBB"), 0644)

		w := doMerge(t, r, "out.bin", util.ChunkMergeRequest{
			FinalFileName: "out.bin",
			ChunkNames:    []string{"c1", "c2"},
			DeleteChunks:  true,
		})
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
		}
		got, _ := os.ReadFile(filepath.Join(dir, "out.bin"))
		if string(got) != "AAABBB" {
			t.Fatalf("merged = %q, want AAABBB", got)
		}
		for _, c := range []string{"c1", "c2"} {
			if _, err := os.Stat(filepath.Join(dir, c)); !os.IsNotExist(err) {
				t.Errorf("chunk %s should be deleted", c)
			}
		}
	})

	t.Run("merge order follows request not lex order", func(t *testing.T) {
		r, dir := setupRouter(t)
		os.WriteFile(filepath.Join(dir, "c1"), []byte("1"), 0644)
		os.WriteFile(filepath.Join(dir, "c2"), []byte("2"), 0644)

		w := doMerge(t, r, "out.bin", util.ChunkMergeRequest{
			FinalFileName: "out.bin",
			ChunkNames:    []string{"c2", "c1"},
		})
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d", w.Code)
		}
		got, _ := os.ReadFile(filepath.Join(dir, "out.bin"))
		if string(got) != "21" {
			t.Fatalf("merged = %q, want 21 (sender order)", got)
		}
	})

	t.Run("single chunk rename", func(t *testing.T) {
		r, dir := setupRouter(t)
		os.WriteFile(filepath.Join(dir, "only.part"), []byte("data"), 0644)

		w := doMerge(t, r, "out.bin", util.ChunkMergeRequest{
			FinalFileName: "out.bin",
			ChunkNames:    []string{"only.part"},
		})
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d", w.Code)
		}
		got, _ := os.ReadFile(filepath.Join(dir, "out.bin"))
		if string(got) != "data" {
			t.Fatalf("merged = %q", got)
		}
		if _, err := os.Stat(filepath.Join(dir, "only.part")); !os.IsNotExist(err) {
			t.Error("single chunk should be renamed away")
		}
	})

	t.Run("missing chunk -> 500", func(t *testing.T) {
		r, _ := setupRouter(t)
		w := doMerge(t, r, "out.bin", util.ChunkMergeRequest{
			FinalFileName: "out.bin",
			ChunkNames:    []string{"nope"},
		})
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", w.Code)
		}
	})

	t.Run("missing header -> 400", func(t *testing.T) {
		r, _ := setupRouter(t)
		w := doMerge(t, r, "", util.ChunkMergeRequest{
			FinalFileName: "out.bin",
			ChunkNames:    []string{"c1"},
		})
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", w.Code)
		}
	})

	t.Run("invalid json -> 400", func(t *testing.T) {
		r, _ := setupRouter(t)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/chunk/merge", bytes.NewReader([]byte("{bad")))
		req.Header.Set(util.HeaderFileName, "out.bin")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", w.Code)
		}
	})
}

func TestMergeFileChunksEdgeCases(t *testing.T) {
	logger := testLogger()

	if err := MergeFileChunks(ChunkMergeConfig{}, "t", logger); err == nil {
		t.Fatal("empty config should error")
	}

	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "same.bin"), []byte("x"), 0644)
	// single chunk already named as final file -> no-op success
	err := MergeFileChunks(ChunkMergeConfig{
		BaseDir: dir, FinalFileName: "same.bin", ChunkNames: []string{"same.bin"},
	}, "t", logger)
	if err != nil {
		t.Fatalf("same-name single chunk: %v", err)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "same.bin"))
	if string(got) != "x" {
		t.Fatalf("content changed: %q", got)
	}
}
