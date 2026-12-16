package upload_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"golang.org/x/time/rate"

	"client-plugin/upload"
	"client-plugin/upload/base"
	"client-plugin/upload/local"
	"client-plugin/upload/split"
	"client-plugin/util"
)

// hookUpload returns err and runs onUpload first, which is how a test simulates
// a newer attempt claiming the chunk while the current one is still running.
type hookUpload struct {
	err      error
	onUpload func()
}

func (h *hookUpload) UploadFile(_ context.Context, _ string, _ int64, _ string,
	_ *rate.Limiter, _ io.ReadCloser, _ bool, _ string, _ *slog.Logger) error {
	if h.onUpload != nil {
		h.onUpload()
	}
	return h.err
}

// A chunk that outlives ChunkExpireTime while a worker still owns it must not
// be resubmitted: that uploads the same object twice and doubles the bandwidth.
func TestCollectExpiredChunksSkipsInFlight(t *testing.T) {
	logger := testLogger()
	stale := time.Now().Add(-3 * time.Minute)

	m := util.NewSafeMap()
	m.Set("0", &split.ChunkState{Index: "0", ObjectName: "f.part.0",
		Acked: int(upload.ChunkStatusTransferring), LastSend: stale, InFlight: true})
	m.Set("1", &split.ChunkState{Index: "1", ObjectName: "f.part.1",
		Acked: int(upload.ChunkStatusTransferFailed), LastSend: stale})

	expired, finished, hasInit := upload.CollectExpiredChunks(m, time.Minute, "t", logger)
	if hasInit {
		t.Fatal("hasInit must stay false")
	}
	if finished {
		t.Fatal("an in-flight chunk must keep the upload unfinished")
	}
	if _, ok := expired["0"]; ok {
		t.Fatal("an in-flight chunk must never be collected as expired")
	}
	if _, ok := expired["1"]; !ok {
		t.Fatal("a failed chunk must still be resubmitted")
	}
}

func TestSubmitLoopSkipsInFlight(t *testing.T) {
	logger := testLogger()
	processed := make(chan string, 4)
	handler := func(_ base.FileOperateInterfaces, task upload.ChunkTask, _ string,
		_ *rate.Limiter, _ bool, _ string, _ *slog.Logger) error {
		processed <- task.Index
		return nil
	}
	pool := upload.NewWorkerPool(base.FileOperateInterfaces{}, 4, upload.RoutingInfo{}, handler, true, "t", logger)
	defer pool.Stop()

	inFlight := &split.ChunkState{Index: "0", ObjectName: "f.part.0",
		Acked: int(upload.ChunkStatusTransferring), InFlight: true}
	failed := &split.ChunkState{Index: "1", ObjectName: "f.part.1",
		Acked: int(upload.ChunkStatusTransferFailed)}
	chunks := util.NewSafeMap()
	chunks.Set("0", inFlight)
	chunks.Set("1", failed)

	upload.StartChunkSubmitLoop(context.Background(), chunks, pool, base.UploadStruct{}, true,
		map[string]*split.ChunkState{"0": inFlight, "1": failed}, "t", logger)

	select {
	case idx := <-processed:
		if idx != "1" {
			t.Fatalf("resubmitted %s, want only the failed chunk 1", idx)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the failed chunk was not resubmitted")
	}
	select {
	case idx := <-processed:
		t.Fatalf("in-flight chunk %s was resubmitted", idx)
	case <-time.After(300 * time.Millisecond):
	}
}

// Regression: the pacing delay ran before the status check, so resubmitting a
// single expired chunk paid ChunkSubmitDelay for every chunk of the file
// (400 chunks = 40s) — and on that path inside ChunkEventLoop, which could not
// handle a ChunkFinished event while it lasted.
func TestSubmitLoopResubmitDoesNotPayDelayForSkippedChunks(t *testing.T) {
	logger := testLogger()
	processed := make(chan string, 4)
	handler := func(_ base.FileOperateInterfaces, task upload.ChunkTask, _ string,
		_ *rate.Limiter, _ bool, _ string, _ *slog.Logger) error {
		processed <- task.Index
		return nil
	}
	pool := upload.NewWorkerPool(base.FileOperateInterfaces{}, 8, upload.RoutingInfo{}, handler, true, "t", logger)
	defer pool.Stop()

	const chunkCount = 400
	chunks := util.NewSafeMap()
	var expired *split.ChunkState
	for i := 0; i < chunkCount; i++ {
		idx := strconv.Itoa(i)
		c := &split.ChunkState{Index: idx, ObjectName: "f.part." + idx,
			Acked: int(upload.ChunkStatusCompleted)}
		if i == chunkCount-1 {
			c.Acked = int(upload.ChunkStatusTransferFailed)
			expired = c
		}
		chunks.Set(idx, c)
	}

	start := time.Now()
	upload.StartChunkSubmitLoop(context.Background(), chunks, pool, base.UploadStruct{}, true,
		map[string]*split.ChunkState{expired.Index: expired}, "t", logger)
	elapsed := time.Since(start)

	if elapsed > 2*time.Second {
		t.Fatalf("resubmitting one chunk took %v: it must not sleep once per chunk of the whole file", elapsed)
	}
	select {
	case idx := <-processed:
		if idx != expired.Index {
			t.Fatalf("resubmitted %s, want only %s", idx, expired.Index)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the expired chunk was not resubmitted")
	}
	select {
	case idx := <-processed:
		t.Fatalf("completed chunk %s was resubmitted", idx)
	case <-time.After(300 * time.Millisecond):
	}
}

func TestInFlightLifecycle(t *testing.T) {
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
			newTask := func(chunks *util.SafeMap) upload.ChunkTask {
				return upload.ChunkTask{Ctx: context.Background(), Index: "0", Chunks: chunks,
					ObjectName: "obj.part.0", Upload: us, Pre: "t"}
			}
			newChunks := func() (*util.SafeMap, *split.ChunkState) {
				c := &split.ChunkState{Index: "0", ObjectName: "obj.part.0", Offset: 2, Size: 3}
				m := util.NewSafeMap()
				m.Set("0", c)
				return m, c
			}

			t.Run("success releases the chunk", func(t *testing.T) {
				chunks, c := newChunks()
				fileOps := base.FileOperateInterfaces{
					DownloadFile: local.NewDownload(dir, "t", logger),
					UploadFile:   &hookUpload{},
				}
				if err := imp.fn(fileOps, newTask(chunks), "", nil, true, "t", logger); err != nil {
					t.Fatalf("%s: %v", imp.name, err)
				}
				if c.Acked != int(upload.ChunkStatusCompleted) || c.InFlight {
					t.Fatalf("ack=%d inFlight=%v, want completed/false", c.Acked, c.InFlight)
				}
				if c.Attempt != 1 {
					t.Fatalf("attempt = %d, want 1", c.Attempt)
				}
			})

			t.Run("failure releases the chunk", func(t *testing.T) {
				chunks, c := newChunks()
				fileOps := base.FileOperateInterfaces{
					DownloadFile: local.NewDownload(dir, "t", logger),
					UploadFile:   &hookUpload{err: errors.New("sink down")},
				}
				if err := imp.fn(fileOps, newTask(chunks), "", nil, true, "t", logger); err == nil {
					t.Fatal("expected upload failure")
				}
				if c.Acked != int(upload.ChunkStatusTransferFailed) || c.InFlight {
					t.Fatalf("ack=%d inFlight=%v, want failed/false", c.Acked, c.InFlight)
				}
			})

			// Regression: the nil-upload branch returned without setting
			// finalErr, so the chunk stayed Transferring forever. With in-flight
			// protection that would strand it until the file-level timeout.
			t.Run("nil UploadFile must not strand the chunk", func(t *testing.T) {
				chunks, c := newChunks()
				fileOps := base.FileOperateInterfaces{DownloadFile: local.NewDownload(dir, "t", logger)}
				if err := imp.fn(fileOps, newTask(chunks), "", nil, true, "t", logger); err == nil {
					t.Fatal("expected nil-upload error")
				}
				if c.Acked != int(upload.ChunkStatusTransferFailed) || c.InFlight {
					t.Fatalf("chunk stranded: ack=%d inFlight=%v", c.Acked, c.InFlight)
				}
			})

			t.Run("stale attempt must not clobber the current owner", func(t *testing.T) {
				chunks, c := newChunks()
				fileOps := base.FileOperateInterfaces{
					DownloadFile: local.NewDownload(dir, "t", logger),
					UploadFile: &hookUpload{
						err: errors.New("sink down"),
						onUpload: func() {
							// A newer worker claims the chunk mid-transfer.
							c.Attempt++
							c.Acked = int(upload.ChunkStatusTransferring)
							c.InFlight = true
						},
					},
				}
				if err := imp.fn(fileOps, newTask(chunks), "", nil, true, "t", logger); err == nil {
					t.Fatal("expected upload failure")
				}
				if c.Acked != int(upload.ChunkStatusTransferring) || !c.InFlight {
					t.Fatalf("stale attempt clobbered the newer state: ack=%d inFlight=%v", c.Acked, c.InFlight)
				}
			})
		})
	}
}
