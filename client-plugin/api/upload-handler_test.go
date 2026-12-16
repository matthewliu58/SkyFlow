package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"client-plugin/config"
	"client-plugin/upload/base"
	"client-plugin/util"
)

func setConfig(t *testing.T, cfg *config.Config) {
	t.Helper()
	old := config.Current
	config.Current = cfg
	t.Cleanup(func() { config.Current = old })
}

func postJSON(t *testing.T, r *gin.Engine, path string, body interface{}, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func localToRemoteUpload(localDir, fileName, newName, uploadURL, mergeURL string) base.UploadStruct {
	return base.UploadStruct{
		File:   base.File{FileName: fileName, NewFileName: newName},
		Proxy:  base.Proxy{LocalDir: localDir},
		Source: base.StorageEndpoint{Type: util.LocalDisk},
		Dest: base.StorageEndpoint{Type: util.RemoteDisk, Params: map[string]interface{}{
			"upload": uploadURL, "merge": mergeURL,
		}},
	}
}

// ---------------- ParseHeadersAndBuildUploadInfo ----------------

func TestParseHeadersAndBuildUploadInfo(t *testing.T) {
	gin.SetMode(gin.TestMode)
	logger := testLogger()
	oldDir := LocalBaseDir
	LocalBaseDir = t.TempDir()
	t.Cleanup(func() { LocalBaseDir = oldDir })

	newCtx := func(body []byte, sizeHeader string) (*gin.Context, *httptest.ResponseRecorder) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/upload", bytes.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		if sizeHeader != "" {
			c.Request.Header.Set(util.HeaderFileSize, sizeHeader)
		}
		return c, w
	}

	us := base.UploadStruct{Source: base.StorageEndpoint{Type: util.LocalDisk}}
	b, _ := json.Marshal(us)

	c, _ := newCtx(b, "123")
	got, size, err := ParseHeadersAndBuildUploadInfo(c, "t", logger)
	if err != nil || size != 123 {
		t.Fatalf("size=%d err=%v, want 123/nil", size, err)
	}
	if got.Proxy.LocalDir != LocalBaseDir {
		t.Fatalf("LocalDisk source must override LocalDir, got %q", got.Proxy.LocalDir)
	}

	// Invalid size header falls back to 0 (computed from source later).
	c, _ = newCtx(b, "not-a-number")
	_, size, err = ParseHeadersAndBuildUploadInfo(c, "t", logger)
	if err != nil || size != 0 {
		t.Fatalf("size=%d err=%v, want 0/nil", size, err)
	}

	// Invalid JSON -> 400 already written.
	c, w := newCtx([]byte("{bad"), "")
	if _, _, err := ParseHeadersAndBuildUploadInfo(c, "t", logger); err == nil {
		t.Fatal("expected parse error")
	}
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", w.Code)
	}
}

// ---------------- V1ClientUploadHandler (DirectUpload e2e) ----------------

func TestV1ClientUploadHandler(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setConfig(t, &config.Config{})
	dir := t.TempDir()
	oldDir := LocalBaseDir
	LocalBaseDir = dir
	t.Cleanup(func() { LocalBaseDir = oldDir })
	content := bytes.Repeat([]byte("client-direct"), 100)
	if err := os.WriteFile(filepath.Join(dir, "src.bin"), content, 0644); err != nil {
		t.Fatal(err)
	}

	gotBody := make(chan []byte, 4)
	upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(32 << 20); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f, _, err := r.FormFile("file")
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		defer f.Close()
		data, _ := io.ReadAll(f)
		gotBody <- data
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(upSrv.Close)
	mergeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(mergeSrv.Close)

	logger := testLogger()
	r := gin.New()
	r.POST("/api/v1/client/upload", V1ClientUploadHandler(logger))

	us := localToRemoteUpload(dir, "src.bin", "dst.bin", upSrv.URL, mergeSrv.URL)
	w := postJSON(t, r, "/api/v1/client/upload", us, map[string]string{util.HeaderFileSize: "1300"})
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	if data := <-gotBody; !bytes.Equal(data, content) {
		t.Fatalf("uploaded %d bytes, want %d", len(data), len(content))
	}

	// Invalid JSON -> 400.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/client/upload", strings.NewReader("{bad"))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid json status = %d, want 400", rec.Code)
	}

	// Unsupported source -> GetFileSize nil -> 500.
	bad := us
	bad.Source = base.StorageEndpoint{Type: "unknown"}
	if w := postJSON(t, r, "/api/v1/client/upload", bad, nil); w.Code != http.StatusInternalServerError {
		t.Fatalf("unsupported source status = %d, want 500", w.Code)
	}
}

// ---------------- V1ProxyUploadHandler (ProxyUpload e2e) ----------------

func TestV1ProxyUploadHandler(t *testing.T) {
	gin.SetMode(gin.TestMode)
	dir := t.TempDir()
	oldDir := LocalBaseDir
	LocalBaseDir = dir
	t.Cleanup(func() { LocalBaseDir = oldDir })
	content := bytes.Repeat([]byte("proxy-redirect"), 100)
	if err := os.WriteFile(filepath.Join(dir, "src.bin"), content, 0644); err != nil {
		t.Fatal(err)
	}

	type captured struct {
		hops string
		body []byte
	}
	got := make(chan captured, 4)
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got <- captured{r.Header.Get(util.HeaderXHops), body}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(proxySrv.Close)
	proxyHost := strings.TrimPrefix(proxySrv.URL, "http://")

	cpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != RoutingURL {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"code": 200, "msg": "ok",
			"data": map[string]interface{}{
				"routing": []map[string]interface{}{{"hops": proxyHost, "rate": 100}},
			},
		})
	}))
	t.Cleanup(cpSrv.Close)
	setConfig(t, &config.Config{ControlHost: cpSrv.URL})
	mergeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(mergeSrv.Close)

	logger := testLogger()
	r := gin.New()
	r.POST("/api/v1/proxy/upload", V1ProxyUploadHandler(logger))

	us := localToRemoteUpload(dir, "src.bin", "dst.bin",
		"http://placeholder.invalid/api/v1/proxy/upload", mergeSrv.URL)
	w := postJSON(t, r, "/api/v1/proxy/upload", us, map[string]string{util.HeaderPre: "tpre"})
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	c := <-got
	if c.hops != proxyHost {
		t.Errorf("X-Hops = %q, want %q", c.hops, proxyHost)
	}
	if !bytes.Equal(c.body, content) {
		t.Errorf("proxied %d bytes, want %d", len(c.body), len(content))
	}
}

func TestV1ProxyUploadHandlerRoutingErrors(t *testing.T) {
	gin.SetMode(gin.TestMode)
	logger := testLogger()
	r := gin.New()
	r.POST("/api/v1/proxy/upload", V1ProxyUploadHandler(logger))
	us := localToRemoteUpload(t.TempDir(), "src.bin", "dst.bin", "http://u", "http://m")

	// Empty routing -> 400.
	emptySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"code": 200, "msg": "ok", "data": map[string]interface{}{"routing": []interface{}{}},
		})
	}))
	t.Cleanup(emptySrv.Close)
	setConfig(t, &config.Config{ControlHost: emptySrv.URL})
	if w := postJSON(t, r, "/api/v1/proxy/upload", us, nil); w.Code != http.StatusBadRequest {
		t.Fatalf("empty routing status = %d, want 400", w.Code)
	}

	// Malformed control plane response -> 500.
	badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "{not-json")
	}))
	t.Cleanup(badSrv.Close)
	config.Current = &config.Config{ControlHost: badSrv.URL}
	if w := postJSON(t, r, "/api/v1/proxy/upload", us, nil); w.Code != http.StatusInternalServerError {
		t.Fatalf("bad CP response status = %d, want 500", w.Code)
	}

	// Unreachable control plane -> 500.
	config.Current = &config.Config{ControlHost: "http://127.0.0.1:1"}
	if w := postJSON(t, r, "/api/v1/proxy/upload", us, nil); w.Code != http.StatusInternalServerError {
		t.Fatalf("unreachable CP status = %d, want 500", w.Code)
	}
}

// ---------------- URL routing bypass (?hops=&rate=) ----------------

func TestBuildBypassRouting(t *testing.T) {
	// No hops param -> normal control-plane flow.
	if _, ok, err := buildBypassRouting("", ""); ok || err != nil {
		t.Fatalf("empty params: ok=%v err=%v, want false/nil", ok, err)
	}

	// hops only -> rate defaults to 0 (unthrottled budget).
	ri, ok, err := buildBypassRouting("1.2.3.4:8095", "")
	if !ok || err != nil || len(ri.Routing) != 1 ||
		ri.Routing[0].Hops != "1.2.3.4:8095" || ri.Routing[0].Rate != 0 {
		t.Fatalf("hops-only: ri=%+v ok=%v err=%v", ri, ok, err)
	}

	// Multi-hop path plus explicit rate.
	ri, ok, err = buildBypassRouting("a:8095,b:8095", "100")
	if !ok || err != nil || ri.Routing[0].Hops != "a:8095,b:8095" || ri.Routing[0].Rate != 100 {
		t.Fatalf("hops+rate: ri=%+v ok=%v err=%v", ri, ok, err)
	}

	// Invalid rate values are rejected.
	for _, bad := range []string{"abc", "-5", "1.5"} {
		if _, _, err := buildBypassRouting("a:8095", bad); err == nil {
			t.Fatalf("rate %q must be rejected", bad)
		}
	}
}

// E2E: with ?hops= the proxy upload must succeed even when the configured
// control-plane is unreachable, and the pinned hops must reach the receiver.
func TestV1ProxyUploadHandlerBypass(t *testing.T) {
	gin.SetMode(gin.TestMode)
	dir := t.TempDir()
	oldDir := LocalBaseDir
	LocalBaseDir = dir
	t.Cleanup(func() { LocalBaseDir = oldDir })
	content := bytes.Repeat([]byte("bypass-route"), 100)
	if err := os.WriteFile(filepath.Join(dir, "src.bin"), content, 0644); err != nil {
		t.Fatal(err)
	}

	type captured struct {
		hops string
		body []byte
	}
	got := make(chan captured, 4)
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got <- captured{r.Header.Get(util.HeaderXHops), body}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(proxySrv.Close)
	proxyHost := strings.TrimPrefix(proxySrv.URL, "http://")

	mergeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(mergeSrv.Close)

	// Deliberately unreachable: any control-plane call would fail the request.
	setConfig(t, &config.Config{ControlHost: "http://127.0.0.1:1"})

	r := gin.New()
	r.POST("/api/v1/proxy/upload", V1ProxyUploadHandler(testLogger()))
	us := localToRemoteUpload(dir, "src.bin", "dst.bin",
		"http://placeholder.invalid/api/v1/proxy/upload", mergeSrv.URL)

	w := postJSON(t, r, "/api/v1/proxy/upload?hops="+proxyHost+"&rate=100", us, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("bypass status = %d, body = %s", w.Code, w.Body.String())
	}
	c := <-got
	if c.hops != proxyHost {
		t.Errorf("X-Hops = %q, want pinned %q", c.hops, proxyHost)
	}
	if !bytes.Equal(c.body, content) {
		t.Errorf("proxied %d bytes, want %d", len(c.body), len(content))
	}

	// Invalid rate -> 400 before any transfer or control-plane call.
	if w := postJSON(t, r, "/api/v1/proxy/upload?hops="+proxyHost+"&rate=abc", us, nil); w.Code != http.StatusBadRequest {
		t.Fatalf("bad rate status = %d, want 400", w.Code)
	}
}
