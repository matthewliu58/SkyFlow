package upload_test

import (
	"client-plugin/upload"
	"client-plugin/upload/base"
	"client-plugin/upload/split"
	"client-plugin/util"
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"golang.org/x/time/rate"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// mkChunks builds a chunk map from index -> (status, lastSend).
func mkChunks(entries map[string]struct {
	status   upload.ChunkStatus
	lastSend time.Time
}) *util.SafeMap {
	m := util.NewSafeMap()
	for idx, e := range entries {
		m.Set(idx, &split.ChunkState{
			Index:      idx,
			ObjectName: "f.part." + idx,
			Acked:      int(e.status),
			LastSend:   e.lastSend,
		})
	}
	return m
}

type chunkEntry = struct {
	status   upload.ChunkStatus
	lastSend time.Time
}

func TestCollectExpiredChunks(t *testing.T) {
	logger := testLogger()
	old := time.Now().Add(-3 * time.Minute)
	recent := time.Now()

	t.Run("all completed", func(t *testing.T) {
		m := mkChunks(map[string]chunkEntry{
			"0": {upload.ChunkStatusCompleted, old},
			"1": {upload.ChunkStatusCompleted, old},
		})
		expired, finished, hasInit := upload.CollectExpiredChunks(m, time.Minute, "t", logger)
		if !finished || hasInit || len(expired) != 0 {
			t.Fatalf("expired=%v finished=%v hasInit=%v", expired, finished, hasInit)
		}
	})

	t.Run("init blocks everything", func(t *testing.T) {
		m := mkChunks(map[string]chunkEntry{
			"0": {upload.ChunkStatusInit, time.Time{}},
			"1": {upload.ChunkStatusTransferring, old},
		})
		_, finished, hasInit := upload.CollectExpiredChunks(m, time.Minute, "t", logger)
		if finished || !hasInit {
			t.Fatalf("finished=%v hasInit=%v, want false/true", finished, hasInit)
		}
	})

	t.Run("expired transferring and failed", func(t *testing.T) {
		m := mkChunks(map[string]chunkEntry{
			"0": {upload.ChunkStatusTransferring, old},
			"1": {upload.ChunkStatusTransferFailed, old},
			"2": {upload.ChunkStatusTransferring, recent},
			"3": {upload.ChunkStatusCompleted, old},
		})
		expired, finished, hasInit := upload.CollectExpiredChunks(m, time.Minute, "t", logger)
		if finished || hasInit {
			t.Fatalf("finished=%v hasInit=%v", finished, hasInit)
		}
		if len(expired) != 2 {
			t.Fatalf("expired = %v, want indexes 0 and 1", expired)
		}
		if _, ok := expired["0"]; !ok {
			t.Error("index 0 should be expired")
		}
		if _, ok := expired["1"]; !ok {
			t.Error("index 1 should be expired")
		}
	})
}

func TestWorkerPoolDirect(t *testing.T) {
	logger := testLogger()
	processed := make(chan string, 10)
	handler := func(_ base.FileOperateInterfaces, task upload.ChunkTask, hops string,
		lim *rate.Limiter, _ bool, _ string, _ *slog.Logger) error {
		if hops != "" || lim != nil {
			t.Errorf("direct worker should have empty hops and nil limiter, got %q/%v", hops, lim)
		}
		processed <- task.Index
		return nil
	}

	pool := upload.NewWorkerPool(base.FileOperateInterfaces{}, 10, upload.RoutingInfo{}, handler, true, "t", logger)
	defer pool.Stop()

	chunks := util.NewSafeMap()
	for i := 0; i < 5; i++ {
		idx := string(rune('0' + i))
		chunks.Set(idx, &split.ChunkState{Index: idx})
		if !pool.Submit(upload.ChunkTask{Index: idx, Chunks: chunks}) {
			t.Fatalf("submit %s failed", idx)
		}
	}
	for i := 0; i < 5; i++ {
		select {
		case <-processed:
		case <-time.After(2 * time.Second):
			t.Fatalf("only %d/5 tasks processed", i)
		}
	}
}

func TestWorkerPoolRedirectBindsPathAndLimiter(t *testing.T) {
	// This test exercises the enabled path of the master switch.
	old := upload.RateLimitEnabled
	upload.RateLimitEnabled = true
	t.Cleanup(func() { upload.RateLimitEnabled = old })

	logger := testLogger()
	done := make(chan struct{}, 1)
	handler := func(_ base.FileOperateInterfaces, _ upload.ChunkTask, hops string,
		lim *rate.Limiter, _ bool, _ string, _ *slog.Logger) error {
		if hops != "hop1:8080" || lim == nil {
			t.Errorf("redirect worker got hops=%q limiter=%v", hops, lim)
		}
		done <- struct{}{}
		return nil
	}

	routing := upload.RoutingInfo{Routing: []upload.PathInfo{{Hops: "hop1:8080", Rate: 100}}}
	pool := upload.NewWorkerPool(base.FileOperateInterfaces{}, 4, routing, handler, true, "t", logger)
	defer pool.Stop()

	pool.Submit(upload.ChunkTask{Index: "0", Chunks: util.NewSafeMap()})
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("redirect task not processed")
	}
}

// With the master switch off (default for pipeline validation), redirect
// workers must still bind the path but carry a nil limiter (unthrottled).
func TestWorkerPoolMasterSwitchOff(t *testing.T) {
	old := upload.RateLimitEnabled
	upload.RateLimitEnabled = false
	t.Cleanup(func() { upload.RateLimitEnabled = old })

	logger := testLogger()
	done := make(chan struct{}, 1)
	handler := func(_ base.FileOperateInterfaces, _ upload.ChunkTask, hops string,
		lim *rate.Limiter, _ bool, _ string, _ *slog.Logger) error {
		if hops != "hop1:8080" || lim != nil {
			t.Errorf("switch off: hops=%q limiter=%v, want path bound and nil limiter", hops, lim)
		}
		done <- struct{}{}
		return nil
	}

	routing := upload.RoutingInfo{Routing: []upload.PathInfo{{Hops: "hop1:8080", Rate: 100}}}
	pool := upload.NewWorkerPool(base.FileOperateInterfaces{}, 4, routing, handler, true, "t", logger)
	defer pool.Stop()

	pool.Submit(upload.ChunkTask{Index: "0", Chunks: util.NewSafeMap()})
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("redirect task not processed")
	}
}

// Regression: every worker used to get its own full-rate limiter, allowing
// up to MaxConcurrency x Rate on a single path. Workers on the same path must
// share one bucket, converted from Mbps to bytes/sec.
func TestWorkerPoolSharedLimiterPerPath(t *testing.T) {
	old := upload.RateLimitEnabled
	upload.RateLimitEnabled = true
	t.Cleanup(func() { upload.RateLimitEnabled = old })

	logger := testLogger()
	limiters := make(chan *rate.Limiter, 32)
	handler := func(_ base.FileOperateInterfaces, _ upload.ChunkTask, _ string,
		lim *rate.Limiter, _ bool, _ string, _ *slog.Logger) error {
		limiters <- lim
		return nil
	}

	// Single path: all 10 workers must share the same limiter instance.
	routing := upload.RoutingInfo{Routing: []upload.PathInfo{{Hops: "hop1:8080", Rate: 100}}}
	pool := upload.NewWorkerPool(base.FileOperateInterfaces{}, 32, routing, handler, true, "t", logger)
	defer pool.Stop()

	const tasks = 20
	for i := 0; i < tasks; i++ {
		pool.Submit(upload.ChunkTask{Index: "0", Chunks: util.NewSafeMap()})
	}

	var first *rate.Limiter
	for i := 0; i < tasks; i++ {
		select {
		case lim := <-limiters:
			if lim == nil {
				t.Fatal("enabled switch must produce a non-nil limiter")
			}
			if first == nil {
				first = lim
				want := rate.Limit(int64(100) * 1024 * 1024 / 8)
				if lim.Limit() != want {
					t.Fatalf("limiter rate = %v, want %v bytes/sec", lim.Limit(), want)
				}
			} else if lim != first {
				t.Fatal("workers on the same path must share one limiter instance")
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("only %d/%d tasks processed", i, tasks)
		}
	}
}

// TestWorkerPoolSubmitAfterStop is a regression test: Stop used to close TaskCh,
// so a late Submit panicked with send on closed channel.
func TestWorkerPoolSubmitAfterStop(t *testing.T) {
	logger := testLogger()
	noop := func(base.FileOperateInterfaces, upload.ChunkTask, string, *rate.Limiter, bool, string, *slog.Logger) error {
		return nil
	}
	pool := upload.NewWorkerPool(base.FileOperateInterfaces{}, 4, upload.RoutingInfo{}, noop, true, "t", logger)
	pool.Stop()
	pool.Submit(upload.ChunkTask{Index: "0"}) // must not panic
}

// TestSubmitLoopRetriesWhenQueueFull is a regression test: the submit loop used
// to break on a full queue, leaving remaining chunks in Init forever and
// stalling the upload until the global timeout.
func TestSubmitLoopRetriesWhenQueueFull(t *testing.T) {
	logger := testLogger()
	gate := make(chan struct{})
	processed := make(chan string, 10)
	handler := func(_ base.FileOperateInterfaces, task upload.ChunkTask, _ string,
		_ *rate.Limiter, _ bool, _ string, _ *slog.Logger) error {
		<-gate // block workers so the queue stays full
		processed <- task.Index
		return nil
	}

	// queue size 1 + blocked workers => queue fills up quickly
	pool := upload.NewWorkerPool(base.FileOperateInterfaces{}, 1, upload.RoutingInfo{}, handler, true, "t", logger)
	defer pool.Stop()

	chunks := mkChunks(map[string]chunkEntry{
		"0": {upload.ChunkStatusInit, time.Time{}},
		"1": {upload.ChunkStatusInit, time.Time{}},
		"2": {upload.ChunkStatusInit, time.Time{}},
	})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	go upload.StartChunkSubmitLoop(ctx, chunks, pool, base.UploadStruct{}, false, nil, "t", logger)

	// 3 chunks x 100ms submit delay: by now the queue is full and the loop is retrying
	time.Sleep(500 * time.Millisecond)
	close(gate)

	for i := 0; i < 3; i++ {
		select {
		case <-processed:
		case <-time.After(4 * time.Second):
			t.Fatalf("only %d/3 chunks submitted (queue-full retry broken)", i)
		}
	}
}

type fakeCompose struct {
	err      error
	gotName  string
	gotParts []string
}

func (f *fakeCompose) ComposeFile(_ context.Context, objectName string, parts []string, _ string, _ *slog.Logger) error {
	f.gotName = objectName
	f.gotParts = append([]string(nil), parts...)
	return f.err
}

func TestChunkEventLoopResults(t *testing.T) {
	logger := testLogger()
	completed := map[string]chunkEntry{
		"0": {upload.ChunkStatusCompleted, time.Now()},
		"1": {upload.ChunkStatusCompleted, time.Now()},
	}

	t.Run("success returns nil and sorted parts", func(t *testing.T) {
		fc := &fakeCompose{}
		fileOps := base.FileOperateInterfaces{ComposeFile: fc}
		chunks := mkChunks(completed)
		events := make(chan upload.ChunkEvent, 1)
		done := make(chan error, 1)
		events <- upload.ChunkEvent{Type: upload.ChunkFinished}

		go upload.ChunkEventLoop(context.Background(), fileOps, base.UploadStruct{}, chunks, nil, events, done, true, "t", logger)
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("want nil, got %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("event loop did not finish")
		}
		if len(fc.gotParts) != 2 || fc.gotParts[0] != "f.part.0" || fc.gotParts[1] != "f.part.1" {
			t.Fatalf("compose parts = %v, want sorted [f.part.0 f.part.1]", fc.gotParts)
		}
	})

	t.Run("compose failure propagates", func(t *testing.T) {
		fileOps := base.FileOperateInterfaces{ComposeFile: &fakeCompose{err: io.ErrUnexpectedEOF}}
		events := make(chan upload.ChunkEvent, 1)
		done := make(chan error, 1)
		events <- upload.ChunkEvent{Type: upload.ChunkFinished}

		go upload.ChunkEventLoop(context.Background(), fileOps, base.UploadStruct{}, mkChunks(completed), nil, events, done, true, "t", logger)
		select {
		case err := <-done:
			if err == nil || !strings.Contains(err.Error(), "compose") {
				t.Fatalf("want compose error, got %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("compose failure was swallowed (done never signaled)")
		}
	})

	t.Run("incomplete chunk propagates", func(t *testing.T) {
		m := mkChunks(map[string]chunkEntry{
			"0": {upload.ChunkStatusCompleted, time.Now()},
			"1": {upload.ChunkStatusTransferFailed, time.Now()},
		})
		fileOps := base.FileOperateInterfaces{ComposeFile: &fakeCompose{}}
		events := make(chan upload.ChunkEvent, 1)
		done := make(chan error, 1)
		events <- upload.ChunkEvent{Type: upload.ChunkFinished}

		go upload.ChunkEventLoop(context.Background(), fileOps, base.UploadStruct{}, m, nil, events, done, true, "t", logger)
		select {
		case err := <-done:
			if err == nil || !strings.Contains(err.Error(), "not completed") {
				t.Fatalf("want incomplete-chunk error, got %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("incomplete chunk was swallowed")
		}
	})

	// Regression: nil ComposeFile used to return without signaling done,
	// hanging RunChunkedUpload until the global timeout.
	t.Run("nil compose signals error", func(t *testing.T) {
		events := make(chan upload.ChunkEvent, 1)
		done := make(chan error, 1)
		events <- upload.ChunkEvent{Type: upload.ChunkFinished}

		go upload.ChunkEventLoop(context.Background(), base.FileOperateInterfaces{}, base.UploadStruct{},
			mkChunks(completed), nil, events, done, true, "t", logger)
		select {
		case err := <-done:
			if err == nil {
				t.Fatal("want error for nil ComposeFile")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("nil ComposeFile hung the event loop")
		}
	})

	t.Run("context cancel propagates", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		done := make(chan error, 1)
		go upload.ChunkEventLoop(ctx, base.FileOperateInterfaces{}, base.UploadStruct{},
			util.NewSafeMap(), nil, make(chan upload.ChunkEvent), done, true, "t", logger)
		select {
		case err := <-done:
			if err == nil {
				t.Fatal("want cancel error")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("cancel not propagated")
		}
	})
}

func TestChunkTimeoutChecker(t *testing.T) {
	logger := testLogger()

	t.Run("emits finished when all completed", func(t *testing.T) {
		m := mkChunks(map[string]chunkEntry{
			"0": {upload.ChunkStatusCompleted, time.Now()},
		})
		events := make(chan upload.ChunkEvent, 4)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go upload.StartChunkTimeoutChecker(ctx, m, 5*time.Millisecond, time.Minute, 0, events, "t", logger)

		select {
		case ev := <-events:
			if ev.Type != upload.ChunkFinished {
				t.Fatalf("event = %v, want ChunkFinished", ev.Type)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("no finished event")
		}
	})

	t.Run("emits expired for stale chunk", func(t *testing.T) {
		m := mkChunks(map[string]chunkEntry{
			"0": {upload.ChunkStatusTransferring, time.Now().Add(-3 * time.Minute)},
			"1": {upload.ChunkStatusCompleted, time.Now()},
		})
		events := make(chan upload.ChunkEvent, 4)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go upload.StartChunkTimeoutChecker(ctx, m, 5*time.Millisecond, time.Minute, 0, events, "t", logger)

		select {
		case ev := <-events:
			if ev.Type != upload.ChunkExpired {
				t.Fatalf("event = %v, want ChunkExpired", ev.Type)
			}
			if _, ok := ev.Indexes["0"]; !ok {
				t.Fatalf("expired indexes = %v, want index 0", ev.Indexes)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("no expired event")
		}
	})
}
