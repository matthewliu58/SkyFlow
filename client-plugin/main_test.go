package main

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
)

// safeBuffer lets the race detector tolerate gin's handler goroutine writes.
type safeBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func newSourceLogger(buf *safeBuffer) *slog.Logger {
	return slog.New(&SourceHandler{handler: slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelInfo})})
}

func TestSourceHandler(t *testing.T) {
	buf := &safeBuffer{}
	logger := newSourceLogger(buf)

	logger.Info("hello", slog.String("k", "v"))
	out := buf.String()
	if !strings.Contains(out, "file=main_test.go") || !strings.Contains(out, "func=") ||
		!strings.Contains(out, "line=") || !strings.Contains(out, "k=v") {
		t.Fatalf("source attrs missing: %s", out)
	}

	h := logger.Handler()
	if !h.Enabled(context.Background(), slog.LevelInfo) || h.Enabled(context.Background(), slog.LevelDebug) {
		t.Fatal("Enabled must delegate to the wrapped handler")
	}

	buf2 := &safeBuffer{}
	withAttrs := slog.New(&SourceHandler{handler: slog.NewTextHandler(buf2, nil)}).With("a", "b")
	withAttrs.Info("x")
	if !strings.Contains(buf2.String(), "a=b") {
		t.Fatalf("WithAttrs lost attrs: %s", buf2.String())
	}

	buf3 := &safeBuffer{}
	withGroup := slog.New(&SourceHandler{handler: slog.NewTextHandler(buf3, nil)}).WithGroup("g")
	withGroup.Info("x", "k", "v")
	if !strings.Contains(buf3.String(), "g.k=v") {
		t.Fatalf("WithGroup lost group: %s", buf3.String())
	}
}

// ensureLocalBaseDir must create the configured staging directory (including
// missing parents) at startup, tolerate re-runs, and reject invalid values.
func TestEnsureLocalBaseDir(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "nested", "storage")

	if err := ensureLocalBaseDir(dir); err != nil {
		t.Fatalf("create nested dir: %v", err)
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		t.Fatalf("dir missing after ensure: %v", err)
	}

	// Idempotent: a second startup must not fail.
	if err := ensureLocalBaseDir(dir); err != nil {
		t.Fatalf("second call: %v", err)
	}

	// Empty config value is rejected instead of silently using the cwd.
	if err := ensureLocalBaseDir(""); err == nil {
		t.Fatal("empty dir must be rejected")
	}

	// A regular file occupying the path is reported, not ignored.
	blocked := filepath.Join(root, "occupied")
	if err := os.WriteFile(blocked, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := ensureLocalBaseDir(blocked); err == nil {
		t.Fatal("path occupied by a regular file must fail")
	}
}

func TestAccessLogMiddleware(t *testing.T) {
	gin.SetMode(gin.TestMode)
	buf := &safeBuffer{}
	logger := newSourceLogger(buf)

	r := gin.New()
	r.Use(AccessLogMiddleware(logger))
	r.GET("/ping", func(c *gin.Context) { c.String(http.StatusCreated, "pong") })

	req := httptest.NewRequest(http.MethodGet, "/ping", nil)
	req.Header.Set("User-Agent", "skyflow-test")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusCreated {
		t.Fatalf("status = %d", w.Code)
	}
	out := buf.String()
	for _, want := range []string{"method=GET", "path=/ping", "status=201", "user_agent=skyflow-test", "latency_ms="} {
		if !strings.Contains(out, want) {
			t.Errorf("access log missing %q: %s", want, out)
		}
	}
}

// The multi-client largefile endpoints were once commented out; assert the
// full route table so they cannot silently disappear again.
func TestRegisterRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	registerRoutes(r, slog.New(slog.NewTextHandler(&safeBuffer{}, nil)))

	want := []string{
		"/api/v1/proxy/upload",
		"/api/v1/proxy/largefile/upload",
		"/api/v1/client/upload",
		"/api/v1/client/largefile/upload",
		"/api/v1/chunk/upload",
		"/api/v1/chunk/merge",
	}
	got := map[string]bool{}
	for _, ri := range r.Routes() {
		if ri.Method == http.MethodPost {
			got[ri.Path] = true
		}
	}
	for _, path := range want {
		if !got[path] {
			t.Errorf("POST %s not registered", path)
		}
	}
	if len(got) != len(want) {
		t.Errorf("route table = %v, want exactly %d POST routes", got, len(want))
	}
}
