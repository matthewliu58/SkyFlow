package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"client-plugin/config"
	"client-plugin/upload/base"
	"client-plugin/util"
)

// fakeNode emulates a proxy/client node. It listens on an ephemeral port and
// points nodePort at it (production default stays 8080).
type fakeNode struct {
	mu     sync.Mutex
	tasks  map[string]base.UploadStruct // keyed by NewFileName
	status int
	delay  time.Duration // optional stall before responding (timeout tests)
}

func newFakeNode(t *testing.T) *fakeNode {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	oldPort := nodePort
	nodePort = strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
	t.Cleanup(func() { nodePort = oldPort })
	f := &fakeNode{tasks: map[string]base.UploadStruct{}, status: http.StatusOK}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var us base.UploadStruct
		_ = json.Unmarshal(body, &us)
		f.mu.Lock()
		f.tasks[us.File.NewFileName] = us
		status := f.status
		delay := f.delay
		f.mu.Unlock()
		if delay > 0 {
			// Abort the stall as soon as the caller cancels the request.
			select {
			case <-time.After(delay):
			case <-r.Context().Done():
				return
			}
		}
		w.WriteHeader(status)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return f
}

func (f *fakeNode) snapshot() map[string]base.UploadStruct {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string]base.UploadStruct, len(f.tasks))
	for k, v := range f.tasks {
		out[k] = v
	}
	return out
}

// ---------------- ProcessLargeFileUpload ----------------

func TestProcessLargeFileUploadWeightedSplit(t *testing.T) {
	f := newFakeNode(t)
	logger := testLogger()
	lf := LargeFile{
		// Two distinct IPs that both reach the fake node.
		VMs: []VM{{IP: "127.0.0.1", Weight: 3}, {IP: "localhost", Weight: 1}},
		Upload: base.UploadStruct{
			File: base.File{FileName: "src.bin", NewFileName: "f.bin"},
		},
	}

	// FileLength=0 -> falls back to the size argument.
	names, err := ProcessLargeFileUpload(context.Background(), false, lf, 1000, "t", logger)
	if err != nil {
		t.Fatalf("ProcessLargeFileUpload: %v", err)
	}
	if len(names) != 2 || names[0] != "f.bin.part.0" || names[1] != "f.bin.part.1" {
		t.Fatalf("names = %v", names)
	}
	tasks := f.snapshot()
	if len(tasks) != 2 {
		t.Fatalf("expected 2 node tasks, got %d", len(tasks))
	}
	t0, t1 := tasks["f.bin.part.0"], tasks["f.bin.part.1"]
	if t0.File.FileStart != 0 || t0.File.FileLength != 750 {
		t.Errorf("vm0 range = [%d,%d), want [0,750)", t0.File.FileStart, t0.File.FileStart+t0.File.FileLength)
	}
	if t1.File.FileStart != 750 || t1.File.FileLength != 250 {
		t.Errorf("vm1 range = [%d,%d), want [750,1000)", t1.File.FileStart, t1.File.FileStart+t1.File.FileLength)
	}

	// directMode=true hits the client endpoint.
	if _, err := ProcessLargeFileUpload(context.Background(), true, lf, 1000, "t", logger); err != nil {
		t.Fatalf("client mode: %v", err)
	}
}

func TestProcessLargeFileUploadErrors(t *testing.T) {
	logger := testLogger()
	lf := LargeFile{Upload: base.UploadStruct{File: base.File{NewFileName: "f.bin"}}}

	if _, err := ProcessLargeFileUpload(context.Background(), false, lf, 100, "t", logger); err == nil ||
		!strings.Contains(err.Error(), "no available VM nodes") {
		t.Fatalf("expected no-VM error, got %v", err)
	}

	lf.VMs = []VM{{IP: "127.0.0.1", Weight: 0}}
	if _, err := ProcessLargeFileUpload(context.Background(), false, lf, 100, "t", logger); err == nil ||
		!strings.Contains(err.Error(), "cannot be 0") {
		t.Fatalf("expected zero-weight error, got %v", err)
	}

	f := newFakeNode(t)
	f.mu.Lock()
	f.status = http.StatusInternalServerError
	f.mu.Unlock()
	lf.VMs = []VM{{IP: "127.0.0.1", Weight: 1}}
	if _, err := ProcessLargeFileUpload(context.Background(), false, lf, 100, "t", logger); err == nil ||
		!strings.Contains(err.Error(), "partial VM upload failures") {
		t.Fatalf("expected node failure error, got %v", err)
	}
}

// ---------------- handleLargeUpload via gin handlers ----------------

func TestV1ClientLargeUploadHandler(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setConfig(t, &config.Config{})
	_ = newFakeNode(t)

	dir := t.TempDir()
	oldDir := LocalBaseDir
	LocalBaseDir = dir
	t.Cleanup(func() { LocalBaseDir = oldDir })
	if err := os.WriteFile(filepath.Join(dir, "src.bin"), make([]byte, 1000), 0644); err != nil {
		t.Fatal(err)
	}

	merged := make(chan util.ChunkMergeRequest, 1)
	mergeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req util.ChunkMergeRequest
		_ = json.Unmarshal(body, &req)
		merged <- req
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(mergeSrv.Close)

	logger := testLogger()
	r := gin.New()
	r.POST("/api/v1/client/large-upload", V1ClientLargeUploadHandler(logger))
	r.POST("/api/v1/proxy/large-upload", V1ProxyLargeUploadHandler(logger))

	lf := LargeFile{
		VMs: []VM{{IP: "127.0.0.1", Weight: 1}, {IP: "localhost", Weight: 1}},
		Upload: base.UploadStruct{
			File:   base.File{FileName: "src.bin", NewFileName: "dst.bin"},
			Proxy:  base.Proxy{LocalDir: dir},
			Source: base.StorageEndpoint{Type: util.LocalDisk},
			Dest: base.StorageEndpoint{Type: util.RemoteDisk, Params: map[string]interface{}{
				"upload": "http://127.0.0.1:8080/api/v1/client/upload", "merge": mergeSrv.URL,
			}},
		},
	}
	w := postJSON(t, r, "/api/v1/client/large-upload", lf, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	var resp struct {
		Status string   `json:"status"`
		Data   []string `json:"data"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.Status != "success" || len(resp.Data) != 2 {
		t.Fatalf("resp = %+v", resp)
	}
	req := <-merged
	// Part names must arrive in numeric merge order.
	if req.FinalFileName != "dst.bin" || len(req.ChunkNames) != 2 ||
		req.ChunkNames[0] != "dst.bin.part.0" || req.ChunkNames[1] != "dst.bin.part.1" {
		t.Fatalf("merge request = %+v", req)
	}

	// Proxy variant reaches the same logic.
	if w := postJSON(t, r, "/api/v1/proxy/large-upload", lf, nil); w.Code != http.StatusOK {
		t.Fatalf("proxy large upload status = %d, body = %s", w.Code, w.Body.String())
	}
}

func TestLargeUploadHandlerErrors(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setConfig(t, &config.Config{})
	_ = newFakeNode(t)
	logger := testLogger()
	r := gin.New()
	r.POST("/large", V1ClientLargeUploadHandler(logger))

	dir := t.TempDir()
	baseUS := base.UploadStruct{
		File:   base.File{FileName: "src.bin", NewFileName: "dst.bin"},
		Proxy:  base.Proxy{LocalDir: dir},
		Source: base.StorageEndpoint{Type: util.LocalDisk},
		Dest: base.StorageEndpoint{Type: util.RemoteDisk, Params: map[string]interface{}{
			"upload": "http://u", "merge": "http://m",
		}},
	}
	vms := []VM{{IP: "127.0.0.1", Weight: 1}}

	// Invalid JSON -> 400.
	req := httptest.NewRequest(http.MethodPost, "/large", strings.NewReader("{bad"))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid json status = %d, want 400", rec.Code)
	}

	// Unsupported source -> GetFileSize nil -> 500.
	lf := LargeFile{VMs: vms, Upload: baseUS}
	lf.Upload.Source = base.StorageEndpoint{Type: "unknown"}
	if w := postJSON(t, r, "/large", lf, nil); w.Code != http.StatusInternalServerError {
		t.Fatalf("nil GetFileSize status = %d, want 500", w.Code)
	}

	// Missing source file -> GetFileSize fails -> 500.
	lf = LargeFile{VMs: vms, Upload: baseUS}
	if w := postJSON(t, r, "/large", lf, nil); w.Code != http.StatusInternalServerError {
		t.Fatalf("missing file status = %d, want 500", w.Code)
	}

	// Multi-VM with unsupported dest -> ComposeFile nil -> 500.
	if err := os.WriteFile(filepath.Join(dir, "src.bin"), make([]byte, 100), 0644); err != nil {
		t.Fatal(err)
	}
	lf = LargeFile{
		VMs:    []VM{{IP: "127.0.0.1", Weight: 1}, {IP: "localhost", Weight: 1}},
		Upload: baseUS,
	}
	lf.Upload.Dest = base.StorageEndpoint{Type: "unknown"}
	if w := postJSON(t, r, "/large", lf, nil); w.Code != http.StatusInternalServerError {
		t.Fatalf("nil ComposeFile status = %d, want 500", w.Code)
	}

	// Merge endpoint fails -> ComposeFile fails -> 500.
	mergeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(mergeSrv.Close)
	lf.Upload.Dest = base.StorageEndpoint{Type: util.RemoteDisk, Params: map[string]interface{}{
		"upload": "http://u", "merge": mergeSrv.URL,
	}}
	if w := postJSON(t, r, "/large", lf, nil); w.Code != http.StatusInternalServerError {
		t.Fatalf("compose failure status = %d, want 500", w.Code)
	}
}

// Regression: VMs sharing an IP must not collapse into one task (the old
// map-by-IP dropped duplicates), and part names must sort numerically even
// past 10 chunks ("part.10" vs "part.2").
func TestProcessLargeFileUploadSameIPVMs(t *testing.T) {
	f := newFakeNode(t)
	logger := testLogger()
	vms := make([]VM, 12)
	for i := range vms {
		vms[i] = VM{IP: "127.0.0.1", Weight: 1}
	}
	lf := LargeFile{
		VMs:    vms,
		Upload: base.UploadStruct{File: base.File{FileName: "src.bin", NewFileName: "f.bin"}},
	}
	names, err := ProcessLargeFileUpload(context.Background(), false, lf, 1200, "t", logger)
	if err != nil {
		t.Fatalf("ProcessLargeFileUpload: %v", err)
	}
	if len(names) != 12 {
		t.Fatalf("expected 12 chunk names, got %d: %v", len(names), names)
	}
	tasks := f.snapshot()
	if len(tasks) != 12 {
		t.Fatalf("expected 12 node tasks (same IP), got %d", len(tasks))
	}
	var total int64
	for i := 0; i < 12; i++ {
		task, ok := tasks[fmt.Sprintf("f.bin.part.%d", i)]
		if !ok {
			t.Fatalf("missing task for part %d", i)
		}
		if task.File.FileStart != int64(i*100) || task.File.FileLength != 100 {
			t.Errorf("part %d range = [%d,%d), want [%d,%d)", i,
				task.File.FileStart, task.File.FileStart+task.File.FileLength, i*100, i*100+100)
		}
		total += task.File.FileLength
	}
	if total != 1200 {
		t.Fatalf("total assigned = %d, want 1200", total)
	}
	sorted := util.SortPartStrings(append([]string(nil), names...))
	for i, name := range sorted {
		if name != fmt.Sprintf("f.bin.part.%d", i) {
			t.Fatalf("numeric sort broken: sorted[%d] = %s", i, name)
		}
	}
}

// Regression: rounding must never hand a VM a zero/negative length; surplus
// VMs are skipped and the assigned ranges still tile the file exactly.
func TestProcessLargeFileUploadTinyFile(t *testing.T) {
	f := newFakeNode(t)
	logger := testLogger()
	lf := LargeFile{
		VMs: []VM{
			{IP: "127.0.0.1", Weight: 1}, {IP: "127.0.0.1", Weight: 1},
			{IP: "127.0.0.1", Weight: 1}, {IP: "127.0.0.1", Weight: 1},
		},
		Upload: base.UploadStruct{File: base.File{FileName: "src.bin", NewFileName: "f.bin"}},
	}
	names, err := ProcessLargeFileUpload(context.Background(), false, lf, 2, "t", logger)
	if err != nil {
		t.Fatalf("ProcessLargeFileUpload: %v", err)
	}
	if len(names) != 2 {
		t.Fatalf("expected 2 chunks for a 2-byte file, got %v", names)
	}
	tasks := f.snapshot()
	if len(tasks) != 2 {
		t.Fatalf("expected 2 node tasks, got %d", len(tasks))
	}
	var total int64
	for _, task := range tasks {
		if task.File.FileLength <= 0 {
			t.Fatalf("non-positive chunk length: %d", task.File.FileLength)
		}
		total += task.File.FileLength
	}
	if total != 2 {
		t.Fatalf("total assigned = %d, want 2", total)
	}
}

// Regression: a single VM must still compose so the part object is renamed
// to the final file name (the old len(list)>1 guard skipped it).
func TestLargeUploadSingleVMCompose(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setConfig(t, &config.Config{})
	_ = newFakeNode(t)

	dir := t.TempDir()
	oldDir := LocalBaseDir
	LocalBaseDir = dir
	t.Cleanup(func() { LocalBaseDir = oldDir })
	if err := os.WriteFile(filepath.Join(dir, "src.bin"), []byte("single-vm-data"), 0644); err != nil {
		t.Fatal(err)
	}

	merged := make(chan util.ChunkMergeRequest, 1)
	mergeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req util.ChunkMergeRequest
		_ = json.Unmarshal(body, &req)
		merged <- req
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(mergeSrv.Close)

	r := gin.New()
	r.POST("/large", V1ClientLargeUploadHandler(testLogger()))
	lf := LargeFile{
		VMs: []VM{{IP: "127.0.0.1", Weight: 1}},
		Upload: base.UploadStruct{
			File:   base.File{FileName: "src.bin", NewFileName: "dst.bin"},
			Proxy:  base.Proxy{LocalDir: dir},
			Source: base.StorageEndpoint{Type: util.LocalDisk},
			Dest: base.StorageEndpoint{Type: util.RemoteDisk, Params: map[string]interface{}{
				"upload": "http://placeholder.invalid/u", "merge": mergeSrv.URL,
			}},
		},
	}
	if w := postJSON(t, r, "/large", lf, nil); w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	req := <-merged
	if req.FinalFileName != "dst.bin" || len(req.ChunkNames) != 1 || req.ChunkNames[0] != "dst.bin.part.0" {
		t.Fatalf("single-VM merge request = %+v", req)
	}
}

// Regression: FileLength<=0 with FileStart>0 must mean "rest of the file".
// The old fallback used the FULL size, pushing the last VM's range past EOF
// so its SplitFilebyRange failed with "start exceeds total file size".
func TestProcessLargeFileUploadStartOffsetFallback(t *testing.T) {
	f := newFakeNode(t)
	lf := LargeFile{
		VMs: []VM{{IP: "127.0.0.1", Weight: 1}, {IP: "localhost", Weight: 1}},
		Upload: base.UploadStruct{
			File: base.File{FileName: "src.bin", NewFileName: "f.bin", FileStart: 400},
		},
	}
	names, err := ProcessLargeFileUpload(context.Background(), false, lf, 1000, "t", testLogger())
	if err != nil {
		t.Fatalf("ProcessLargeFileUpload: %v", err)
	}
	if len(names) != 2 {
		t.Fatalf("names = %v", names)
	}
	tasks := f.snapshot()
	t0, t1 := tasks["f.bin.part.0"], tasks["f.bin.part.1"]
	if t0.File.FileStart != 400 || t0.File.FileLength != 300 {
		t.Errorf("vm0 range = [%d,%d), want [400,700)", t0.File.FileStart, t0.File.FileStart+t0.File.FileLength)
	}
	if t1.File.FileStart != 700 || t1.File.FileLength != 300 {
		t.Errorf("vm1 range = [%d,%d), want [700,1000)", t1.File.FileStart, t1.File.FileStart+t1.File.FileLength)
	}
}

func TestProcessLargeFileUploadStartOutOfRange(t *testing.T) {
	lf := LargeFile{
		VMs:    []VM{{IP: "127.0.0.1", Weight: 1}},
		Upload: base.UploadStruct{File: base.File{NewFileName: "f.bin", FileStart: 100}},
	}
	if _, err := ProcessLargeFileUpload(context.Background(), false, lf, 100, "t", testLogger()); err == nil ||
		!strings.Contains(err.Error(), "out of range") {
		t.Fatalf("expected out-of-range error, got %v", err)
	}
}

func TestProcessLargeFileUploadNegativeWeight(t *testing.T) {
	lf := LargeFile{
		VMs:    []VM{{IP: "127.0.0.1", Weight: -1}},
		Upload: base.UploadStruct{File: base.File{NewFileName: "f.bin"}},
	}
	if _, err := ProcessLargeFileUpload(context.Background(), false, lf, 100, "t", testLogger()); err == nil ||
		!strings.Contains(err.Error(), "negative") {
		t.Fatalf("expected negative-weight error, got %v", err)
	}
}

// Regression: a local-disk source without proxy.local_dir must fall back to
// LocalBaseDir for BOTH the coordinator's size query and the fan-out tasks.
func TestLargeUploadLocalDirBackfill(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setConfig(t, &config.Config{})
	f := newFakeNode(t)

	dir := t.TempDir()
	oldDir := LocalBaseDir
	LocalBaseDir = dir
	t.Cleanup(func() { LocalBaseDir = oldDir })
	if err := os.WriteFile(filepath.Join(dir, "src.bin"), make([]byte, 100), 0644); err != nil {
		t.Fatal(err)
	}

	merged := make(chan util.ChunkMergeRequest, 1)
	mergeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req util.ChunkMergeRequest
		_ = json.Unmarshal(body, &req)
		merged <- req
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(mergeSrv.Close)

	r := gin.New()
	r.POST("/large", V1ClientLargeUploadHandler(testLogger()))
	lf := LargeFile{
		VMs: []VM{{IP: "127.0.0.1", Weight: 1}},
		Upload: base.UploadStruct{
			File:   base.File{FileName: "src.bin", NewFileName: "dst.bin"},
			Source: base.StorageEndpoint{Type: util.LocalDisk}, // no Proxy.LocalDir
			Dest: base.StorageEndpoint{Type: util.RemoteDisk, Params: map[string]interface{}{
				"upload": "http://placeholder.invalid/u", "merge": mergeSrv.URL,
			}},
		},
	}
	if w := postJSON(t, r, "/large", lf, nil); w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	<-merged
	for _, task := range f.snapshot() {
		if task.Proxy.LocalDir != dir {
			t.Fatalf("fan-out task local_dir = %q, want backfilled %q", task.Proxy.LocalDir, dir)
		}
	}
}

// Regression: the overall timeout must cancel in-flight node requests (they
// are bound to the handler ctx); the old code leaked them via DefaultClient.
func TestLargeUploadTimeoutCancelsFanout(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setConfig(t, &config.Config{})
	f := newFakeNode(t)
	f.mu.Lock()
	f.delay = 5 * time.Second
	f.mu.Unlock()

	oldTimeout := LargeFileUploadTimeout
	LargeFileUploadTimeout = 100 * time.Millisecond
	t.Cleanup(func() { LargeFileUploadTimeout = oldTimeout })

	dir := t.TempDir()
	oldDir := LocalBaseDir
	LocalBaseDir = dir
	t.Cleanup(func() { LocalBaseDir = oldDir })
	if err := os.WriteFile(filepath.Join(dir, "src.bin"), make([]byte, 10), 0644); err != nil {
		t.Fatal(err)
	}

	r := gin.New()
	r.POST("/large", V1ClientLargeUploadHandler(testLogger()))
	lf := LargeFile{
		VMs: []VM{{IP: "127.0.0.1", Weight: 1}},
		Upload: base.UploadStruct{
			File:   base.File{FileName: "src.bin", NewFileName: "dst.bin"},
			Source: base.StorageEndpoint{Type: util.LocalDisk},
			Dest: base.StorageEndpoint{Type: util.RemoteDisk, Params: map[string]interface{}{
				"upload": "http://u", "merge": "http://m",
			}},
		},
	}
	start := time.Now()
	w := postJSON(t, r, "/large", lf, nil)
	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "timed out") {
		t.Fatalf("status = %d, body = %s, want timeout 500", w.Code, w.Body.String())
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("timeout path took %v, fan-out was not canceled promptly", elapsed)
	}
}
