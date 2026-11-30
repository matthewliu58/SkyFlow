package upload_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/time/rate"

	"client-plugin/config"
	"client-plugin/upload"
	"client-plugin/upload/base"
	"client-plugin/upload/local"
	"client-plugin/upload/split"
	"client-plugin/util"
)

// captureUpload records the uploaded bytes, or fails with err.
type captureUpload struct {
	err error
	got chan []byte
}

func (c *captureUpload) UploadFile(_ context.Context, _ string, _ int64, _ string,
	_ *rate.Limiter, reader io.ReadCloser, _ bool, _ string, _ *slog.Logger) error {
	if c.err != nil {
		return c.err
	}
	data, _ := io.ReadAll(reader)
	c.got <- data
	return nil
}

func chunkStatus(t *testing.T, chunks *util.SafeMap, index string) upload.ChunkStatus {
	t.Helper()
	v, ok := chunks.Get(index)
	if !ok {
		t.Fatalf("chunk %s missing", index)
	}
	return upload.ChunkStatus(v.(*split.ChunkState).Acked)
}

func TestImpSuccessAndFailures(t *testing.T) {
	logger := testLogger()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "src.bin"), []byte("0123456789"), 0644); err != nil {
		t.Fatal(err)
	}
	us := base.UploadStruct{
		File:  base.File{FileName: "src.bin", NewFileName: "dst.bin"},
		Proxy: base.Proxy{LocalDir: dir},
	}

	imps := []struct {
		name string
		fn   func(base.FileOperateInterfaces, upload.ChunkTask, string, *rate.Limiter, bool, string, *slog.Logger) error
	}{
		{"direct", upload.DirectUpload},
		{"redirect", upload.ProxyUpload},
	}
	for _, imp := range imps {
		t.Run(imp.name, func(t *testing.T) {
			newTask := func(chunks *util.SafeMap, ctx context.Context) upload.ChunkTask {
				return upload.ChunkTask{Ctx: ctx, Index: "0", Chunks: chunks,
					ObjectName: "obj.part.0", Upload: us, Pre: "t"}
			}
			newChunks := func() *util.SafeMap {
				m := util.NewSafeMap()
				m.Set("0", &split.ChunkState{Index: "0", ObjectName: "obj.part.0", Offset: 2, Size: 3})
				return m
			}

			// Success: reads [2,5) from source and marks completed.
			cap := &captureUpload{got: make(chan []byte, 1)}
			fileOps := base.FileOperateInterfaces{
				DownloadFile: local.NewDownload(dir, "t", logger),
				UploadFile:   cap,
			}
			chunks := newChunks()
			if err := imp.fn(fileOps, newTask(chunks, context.Background()), "", nil, true, "t", logger); err != nil {
				t.Fatalf("%s: %v", imp.name, err)
			}
			if data := <-cap.got; string(data) != "234" {
				t.Fatalf("uploaded %q, want 234", data)
			}
			if s := chunkStatus(t, chunks, "0"); s != upload.ChunkStatusCompleted {
				t.Fatalf("status = %d, want completed", s)
			}

			// Missing chunk index.
			if err := imp.fn(fileOps, newTask(util.NewSafeMap(), context.Background()), "", nil, true, "t", logger); err == nil {
				t.Fatal("expected missing-chunk error")
			}

			// Canceled context -> failed status.
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			chunks = newChunks()
			if err := imp.fn(fileOps, newTask(chunks, ctx), "", nil, true, "t", logger); err == nil {
				t.Fatal("expected canceled error")
			}
			if s := chunkStatus(t, chunks, "0"); s != upload.ChunkStatusTransferFailed {
				t.Fatalf("status = %d, want failed", s)
			}

			// DownloadFile nil -> error via GetTransferReader.
			chunks = newChunks()
			if err := imp.fn(base.FileOperateInterfaces{UploadFile: cap},
				newTask(chunks, context.Background()), "", nil, true, "t", logger); err == nil {
				t.Fatal("expected nil-download error")
			}

			// UploadFile nil -> ErrInterfaceNotImplemented.
			foNoUp := base.FileOperateInterfaces{DownloadFile: local.NewDownload(dir, "t", logger)}
			if err := imp.fn(foNoUp, newTask(newChunks(), context.Background()), "", nil, true, "t", logger); err == nil {
				t.Fatal("expected nil-upload error")
			}

			// Upload failure -> failed status.
			failUp := base.FileOperateInterfaces{
				DownloadFile: local.NewDownload(dir, "t", logger),
				UploadFile:   &captureUpload{err: errors.New("sink down")},
			}
			chunks = newChunks()
			if err := imp.fn(failUp, newTask(chunks, context.Background()), "", nil, true, "t", logger); err == nil {
				t.Fatal("expected upload failure")
			}
			if s := chunkStatus(t, chunks, "0"); s != upload.ChunkStatusTransferFailed {
				t.Fatalf("status = %d, want failed", s)
			}
		})
	}

	// DirectUpload additionally validates the chunk type assertion.
	bad := util.NewSafeMap()
	bad.Set("0", "not-a-chunk")
	task := upload.ChunkTask{Ctx: context.Background(), Index: "0", Chunks: bad, Upload: us}
	if err := upload.DirectUpload(base.FileOperateInterfaces{}, task, "", nil, true, "t", logger); err == nil {
		t.Fatal("expected type-assert error")
	}
}

func TestGetTransferReaderErrors(t *testing.T) {
	logger := testLogger()
	us := base.UploadStruct{File: base.File{FileName: "src.bin"}}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := upload.GetTransferReader(ctx, base.FileOperateInterfaces{}, us, 0, 0, "o", true, "t", logger); err == nil {
		t.Fatal("expected canceled error")
	}
	if _, err := upload.GetTransferReader(context.Background(), base.FileOperateInterfaces{}, us, 0, 0, "o", true, "t", logger); err == nil {
		t.Fatal("expected nil-download error")
	}
	fileOps := base.FileOperateInterfaces{DownloadFile: local.NewDownload(t.TempDir(), "t", logger)}
	if _, err := upload.GetTransferReader(context.Background(), fileOps, us, 0, 0, "o", true, "t", logger); err == nil {
		t.Fatal("expected missing-file error")
	}
}

func TestNewFileOperateInterfaces(t *testing.T) {
	logger := testLogger()
	old := config.Current
	config.Current = &config.Config{}
	t.Cleanup(func() { config.Current = old })

	us := base.UploadStruct{
		Proxy:  base.Proxy{LocalDir: t.TempDir()},
		Source: base.StorageEndpoint{Type: util.LocalDisk},
		Dest: base.StorageEndpoint{Type: util.RemoteDisk, Params: map[string]interface{}{
			"upload": "http://u", "merge": "http://m",
		}},
	}
	fileOps := upload.NewFileOperateInterfaces(true, us, "t", logger)
	if fileOps.GetFileSize == nil || fileOps.DownloadFile == nil || fileOps.UploadFile == nil || fileOps.ComposeFile == nil {
		t.Fatalf("interfaces not initialized: %+v", fileOps)
	}

	us.Source = base.StorageEndpoint{Type: "unknown"}
	fileOps = upload.NewFileOperateInterfaces(true, us, "t", logger)
	if fileOps.GetFileSize != nil || fileOps.UploadFile != nil {
		t.Fatal("unsupported source should yield nil interfaces")
	}
}

func TestSubmitQueueFull(t *testing.T) {
	p := &upload.WorkerPool{TaskCh: make(chan upload.ChunkTask, 1)}
	if !p.Submit(upload.ChunkTask{Index: "0"}) {
		t.Fatal("first submit should succeed")
	}
	if p.Submit(upload.ChunkTask{Index: "1"}) {
		t.Fatal("submit on full queue should return false")
	}
}

func TestStartChunkSubmitLoopResubmit(t *testing.T) {
	logger := testLogger()
	processed := make(chan string, 4)
	handler := func(_ base.FileOperateInterfaces, task upload.ChunkTask, _ string,
		_ *rate.Limiter, _ bool, _ string, _ *slog.Logger) error {
		processed <- task.Index
		return nil
	}
	pool := upload.NewWorkerPool(base.FileOperateInterfaces{}, 10, upload.RoutingInfo{}, handler, true, "t", logger)
	defer pool.Stop()

	old := time.Now().Add(-time.Hour)
	chunks := mkChunks(map[string]chunkEntry{
		"0": {upload.ChunkStatusTransferFailed, old},
		"1": {upload.ChunkStatusCompleted, old},
		"2": {upload.ChunkStatusInit, time.Time{}},
	})
	v, _ := chunks.Get("0")
	indexes := map[string]*split.ChunkState{"0": v.(*split.ChunkState)}

	upload.StartChunkSubmitLoop(context.Background(), chunks, pool, base.UploadStruct{}, true, indexes, "t", logger)
	select {
	case idx := <-processed:
		if idx != "0" {
			t.Fatalf("resubmitted %s, want only 0", idx)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("failed chunk was not resubmitted")
	}
	select {
	case idx := <-processed:
		t.Fatalf("unexpected extra resubmission: %s", idx)
	default:
	}

	// Canceled context exits without submitting anything.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	upload.StartChunkSubmitLoop(ctx, chunks, pool, base.UploadStruct{}, false, nil, "t", logger)
	select {
	case idx := <-processed:
		t.Fatalf("canceled loop submitted %s", idx)
	default:
	}
}
