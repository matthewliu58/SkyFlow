package upload

import (
	"client-plugin/upload/base"
	"client-plugin/upload/split"
	"client-plugin/util"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand"
	"time"

	"golang.org/x/time/rate"
)

var (
	ErrFileSizeFailed          = errors.New("get file size failed")
	ErrChunkSplitFailed        = errors.New("split file failed")
	ErrUploadTimeout           = errors.New("upload timeout")
	ErrInterfaceNotImplemented = errors.New("implementation is nil")
)

type (
	ChunkStatus int
)

const (
	ChunkStatusInit           ChunkStatus = 0
	ChunkStatusTransferring   ChunkStatus = 1
	ChunkStatusTransferFailed ChunkStatus = 2
	ChunkStatusCompleted      ChunkStatus = 3
)

const (
	MaxConcurrency          = 10
	QueueBufferSize         = 100
	CheckInterval           = 2 * time.Second  // Chunk timeout check interval
	ChunkExpireTime         = 2 * time.Minute  // Chunk expire retransmission threshold
	UploadTimeout           = 30 * time.Minute // Overall upload timeout duration
	TaskSubmitRetryInterval = 1 * time.Second
	ChunkSubmitDelay        = 100 * time.Millisecond
	//ChunkSizeInMemory       = 512 * 1024 * 1024 // 512MB
)

type (
	ChunkEventType int
)

const (
	ChunkExpired ChunkEventType = iota
	ChunkFinished
)

type ChunkEvent struct {
	Type    ChunkEventType               // Event type
	Indexes map[string]*split.ChunkState // Expired chunk indexes
}

type ChunkTask struct {
	Ctx        context.Context // Context with request ID
	Index      string
	Chunks     *util.SafeMap
	ObjectName string
	Upload     base.UploadStruct
	Pre        string // Log prefix
}

type PathInfo struct {
	Hops string `json:"hops"`
	Rate int64  `json:"rate"`
	//Weight int64  `json:"weight"`
}

type RoutingInfo struct {
	Routing []PathInfo `json:"routing"`
}

type WorkerPool struct {
	TaskCh chan ChunkTask
	cancel func() // New: goroutine pool exit signal
}

// -------------------------- 6. Core functions --------------------------

// withChunk runs fn on the chunk under the SafeMap write lock, so mutable
// status fields (Acked/LastSend) are never accessed concurrently without sync.
func withChunk(chunks *util.SafeMap, index string, fn func(*split.ChunkState)) {
	_ = chunks.Update(index, func(v interface{}) error {
		if c, ok := v.(*split.ChunkState); ok {
			fn(c)
		}
		return nil
	})
}

// StartChunkTimeoutChecker uses context propagation, adds global timeout control
// New parameter:
//
//	globalTimeout - overall checker timeout duration (0 means no limit, controlled only by ctx)
func StartChunkTimeoutChecker(
	ctx context.Context,
	s *util.SafeMap,
	interval time.Duration,
	expire time.Duration,
	globalTimeout time.Duration, // New: overall checker timeout duration
	events chan<- ChunkEvent,
	logPrefix string,
	logger *slog.Logger,
) {

	// 2. Build context with global timeout (core fix: add timeout control)
	var cancel func()
	if globalTimeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, globalTimeout)
		defer cancel() // Ensure resource release on timeout/exit
	}

	// 3. Initialize ticker
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	logger.Info("StartChunkTimeoutChecker",
		slog.String("pre", logPrefix),
		slog.Duration("interval", interval),
		slog.Duration("expire", expire),
		slog.Duration("global_timeout", globalTimeout))

	// 4. Loop logic: add global timeout exit branch
	for {
		select {
		case <-ticker.C:
			expired, finished, hasInitSendingChunk := CollectExpiredChunks(s, expire, logPrefix, logger)

			// Original business logic: check chunk status and send events
			if !hasInitSendingChunk {
				if finished {
					events <- ChunkEvent{Type: ChunkFinished}
					logger.Info("Chunk checker exit: all chunks finished", slog.String("pre", logPrefix))
					return // Normal exit
				}
				if len(expired) > 0 {
					events <- ChunkEvent{Type: ChunkExpired, Indexes: expired}
					logger.Warn("Chunk checker detect expired chunks",
						slog.String("pre", logPrefix),
						slog.Any("expired_indexes", expired))
				}
			}

		case <-ctx.Done():
			// Context ended (timeout/manual cancel), exit loop
			err := ctx.Err()
			if errors.Is(err, context.DeadlineExceeded) {
				logger.Warn("Chunk checker exit: global timeout reached",
					slog.String("pre", logPrefix),
					slog.Duration("timeout", globalTimeout))
			} else {
				logger.Info("Chunk checker exit: context canceled",
					slog.String("pre", logPrefix),
					slog.Any("err", err))
			}
			return // Timeout/cancel exit
		}
	}
}

// CollectExpiredChunks replaces Acked with status enum
func CollectExpiredChunks(
	s *util.SafeMap,
	expire time.Duration,
	logPrefix string,
	logger *slog.Logger,
) (expired map[string]*split.ChunkState, finished, hasInitSendingChunk bool) {
	now := time.Now()
	expired = make(map[string]*split.ChunkState)
	finished = true // Assume all are acked initially

	logger.Info("CollectExpiredChunks", slog.String("pre", logPrefix),
		slog.Any("now", now), slog.Any("expire", expire))

	for key := range s.GetAll() {
		var c *split.ChunkState
		var status ChunkStatus
		var lastSend time.Time
		var inFlight bool
		withChunk(s, key, func(cs *split.ChunkState) {
			c, status, lastSend, inFlight = cs, ChunkStatus(cs.Acked), cs.LastSend, cs.InFlight
		})
		if c == nil {
			continue
		}

		// Cannot resubmit before initial transmission completes
		if status == ChunkStatusInit {
			logger.Warn("Resubmit rejected, initial transmission is still in progress",
				slog.String("pre", logPrefix), slog.String("index", c.Index))
			return expired, false, true
		}

		if status == ChunkStatusTransferring || status == ChunkStatusTransferFailed {
			finished = false // If any is not acked, it's not finished
			if inFlight {
				// A worker still owns the chunk: expiring it would start a
				// second upload of the same object. A stalled transfer is the
				// transport's job to fail, not the checker's.
				continue
			}
			if !lastSend.IsZero() && now.Sub(lastSend) > expire {
				expired[c.Index] = c
			}
		}
	}

	return expired, finished, false
}

// RateLimitEnabled is the MASTER SWITCH for client-side upload throttling.
// Every upload backend (gcs/s3/remote proxy modes and gcs-client/s3-client/
// remote-client direct modes) honors the limiter built in NewWorkerPool from
// the control-plane per-path Rate; a nil limiter means "send unthrottled".
//
// Currently DISABLED on purpose: we are validating the end-to-end transfer
// pipeline first. Flip this to true to re-enable throttling globally — no
// backend code needs to change.
var RateLimitEnabled = false

// throughputMbps converts a byte count and an elapsed duration into Mbit/s.
// Observability only: it reports what actually went over the wire, so a
// throttled run can be compared against the configured per-path Rate.
func throughputMbps(n int64, d time.Duration) float64 {
	if n <= 0 || d <= 0 {
		return 0
	}
	return float64(n) * 8 / d.Seconds() / 1024 / 1024
}

// NewWorkerPool context propagation + new cancel logic
func NewWorkerPool(
	fileOps base.FileOperateInterfaces,
	queueSize int,
	routingInfo RoutingInfo,
	handler func(base.FileOperateInterfaces, ChunkTask, string, *rate.Limiter, bool, string, *slog.Logger) error,
	inMemory bool,
	logPrefix string,
	logger *slog.Logger,
) *WorkerPool {
	taskCh := make(chan ChunkTask, queueSize)
	// New: create cancel context for stopping worker pool
	ctx, cancel := context.WithCancel(context.Background())

	p := &WorkerPool{
		TaskCh: taskCh,
		cancel: cancel, // Save cancel function
	}
	logger.Info("NewWorkerPool", slog.String("pre", logPrefix), "queueSize", queueSize)

	// Extract common worker execution function, eliminate duplicate code
	runWorker := func(workerID int, hops string, limiter *rate.Limiter, workerType string) {
		// Never log the limiter struct itself: fmt reflects over its internals
		// non-atomically and races with WaitN's atomic token updates. Limit() and
		// Burst() only read immutable fields, so they are safe to log.
		workerAttrs := []any{
			slog.String("pre", logPrefix), "worker", workerID,
			slog.String("hops", hops), slog.Bool("throttled", limiter != nil),
		}
		if limiter != nil {
			workerAttrs = append(workerAttrs,
				slog.Float64("rateMbps", float64(limiter.Limit())*8/1024/1024), "burstBytes", limiter.Burst())
		}
		logger.Info(fmt.Sprintf("Worker for %s init", workerType), workerAttrs...)

		for {
			select {
			case <-ctx.Done(): // Listen for cancel signal
				logger.Info("Worker exit: context canceled", slog.String("pre", logPrefix), "worker", workerID)
				return
			case task, ok := <-taskCh: // Listen on task channel (ok=false when closed)
				if !ok {
					logger.Info("Worker exit: task channel closed", slog.String("pre", logPrefix), "worker", workerID)
					return
				}

				err := handler(
					fileOps,
					task,
					hops,
					limiter,
					inMemory,
					logPrefix,
					logger,
				)

				if err != nil {
					logger.Error("handle task", slog.String("pre", logPrefix), "worker", workerID, "err", err)
				} else {
					logger.Info("handle task", slog.String("pre", logPrefix), "worker", workerID, "task", task.Index)
				}
			}
		}
	}

	workerNum := len(routingInfo.Routing)
	if workerNum <= 0 {
		// Direct branch: hops is empty, limiter is nil. No routing path means no
		// per-path Rate, so rate limiting cannot apply here at all — say so out
		// loud instead of letting an empty throttled=true search look like a bug.
		logger.Info("no routing path: direct mode, rate limiting not applicable",
			slog.String("pre", logPrefix), slog.Bool("rateLimitSwitch", RateLimitEnabled))
		for i := 0; i < MaxConcurrency; i++ {
			go runWorker(i, "", nil, "direct")
		}
	} else {
		// Redirect branch: initialize limiter and hops
		rand.Seed(time.Now().UnixNano())
		// One shared limiter per path: the control-plane Rate is a per-path
		// budget, so workers assigned to the same path must share a single
		// bucket instead of each holding a full-rate copy (which used to
		// allow up to MaxConcurrency x Rate on one path).
		pathLimiters := make(map[int]*rate.Limiter)
		for i := 0; i < MaxConcurrency; i++ {
			index := rand.Intn(workerNum)
			pathInfo := routingInfo.Routing[index]
			var limiter *rate.Limiter
			if RateLimitEnabled {
				limiter = pathLimiters[index]
				if limiter == nil {
					bytesPerSec := pathInfo.Rate * 1024 * 1024 / 8 // Mbps → bytes/sec
					// Rate <= 0 means no usable budget; keep nil (unthrottled)
					// rather than building a zero-rate limiter that fails every read.
					if bytesPerSec > 0 {
						limiter = rate.NewLimiter(rate.Limit(bytesPerSec), int(bytesPerSec))
						// One line per (upload, path): the numbers a tester needs to
						// predict wall-clock time without measuring anything.
						logger.Info("rate limiter created for path", slog.String("pre", logPrefix),
							"pathIndex", index, "rateMbps", pathInfo.Rate,
							"bytesPerSec", bytesPerSec, "burstBytes", int(bytesPerSec))
					} else {
						logger.Info("rate limiter skipped: non-positive rate, path stays unthrottled",
							slog.String("pre", logPrefix), "pathIndex", index, "rateMbps", pathInfo.Rate)
					}
					pathLimiters[index] = limiter
				}
			}
			go runWorker(i, pathInfo.Hops, limiter, "redirect")
		}
	}
	return p
}

// Stop terminates the worker pool via context cancel.
// TaskCh is intentionally NOT closed: submit goroutines may still call Submit
// after stop, and sending on a closed channel would panic.
func (p *WorkerPool) Stop() {
	if p.cancel != nil {
		p.cancel() // Trigger ctx.Done() for all workers
	}
}

// ChunkEventLoop status enum replaces Acked + listen for cancel signal
func ChunkEventLoop(ctx context.Context, fileOps base.FileOperateInterfaces, upload base.UploadStruct,
	chunks *util.SafeMap, workerPool *WorkerPool, events <-chan ChunkEvent, done chan<- error, inMemory bool,
	logPrefix string, logger *slog.Logger) {

	logger.Info("ChunkEventLoop", slog.String("pre", logPrefix))

	for {
		select {
		case ev, ok := <-events: // Listen on events channel (ok=false when closed)
			if !ok {
				logger.Error("ChunkEventLoop exit: events channel closed unexpectedly", slog.String("pre", logPrefix))
				done <- fmt.Errorf("chunk events channel closed unexpectedly")
				return
			}
			switch ev.Type {
			case ChunkExpired:
				logger.Warn("ChunkExpired", slog.String("pre", logPrefix), "indexes", ev.Indexes)
				StartChunkSubmitLoop(ctx, chunks, workerPool, upload, true, ev.Indexes, logPrefix, logger)

			case ChunkFinished:
				logger.Info("ChunkFinished_Time", slog.String("pre", logPrefix),
					slog.String("fileName", upload.File.NewFileName), slog.Time("time", time.Now()))

				var parts []string
				for key := range chunks.GetAll() {
					var status ChunkStatus
					var objectName, index string
					withChunk(chunks, key, func(c *split.ChunkState) {
						status, objectName, index = ChunkStatus(c.Acked), c.ObjectName, c.Index
					})

					// Use enum to check status
					if status != ChunkStatusCompleted {
						logger.Error("upload failed", slog.String("pre", logPrefix),
							slog.String("fileName", upload.File.NewFileName), "index", index)
						done <- fmt.Errorf("chunk %s of %s not completed", index, upload.File.NewFileName)
						return
					}
					logger.Info("upload success", slog.String("pre", logPrefix), slog.String("fileName",
						upload.File.NewFileName), "index", index, "ObjectName", objectName)
					parts = append(parts, objectName)
				}

				parts = util.SortPartStrings(parts)

				if fileOps.ComposeFile == nil {
					logger.Error("ComposeFile is nil", slog.String("pre", logPrefix))
					done <- fmt.Errorf("%w: ComposeFile is nil", ErrInterfaceNotImplemented)
					return
				}
				// The merge gets its own clock: the upload budget is spent on
				// transferring chunks, and a merge that starts with seconds to
				// spare must not fail after all the bandwidth was paid for.
				mergeCtx, cancelMerge := util.NewMergeContext(ctx)
				defer cancelMerge()
				if err := fileOps.ComposeFile.ComposeFile(mergeCtx, upload.File.NewFileName, parts, logPrefix, logger); err != nil {
					logger.Error("Compose failed", slog.String("pre", logPrefix),
						slog.String("fileName", upload.File.NewFileName), slog.Any("err", err))
					done <- fmt.Errorf("compose %s failed: %w", upload.File.NewFileName, err)
					return
				}

				// Clean up local parts only after compose succeeded
				if !inMemory {
					_ = util.DeleteFilesInDir(upload.Proxy.LocalDir, parts, logPrefix, logger)
				}
				done <- nil
				return
			}

		case <-ctx.Done(): // Listen for main context cancel signal (timeout/manual termination)
			logger.Info("ChunkEventLoop exit: context canceled", slog.String("pre", logPrefix), "err", ctx.Err())
			done <- fmt.Errorf("chunk event loop canceled: %w", ctx.Err())
			return
		}
	}
}

// Submit preserves original logic, compatible with logPrefix
func (p *WorkerPool) Submit(task ChunkTask) bool {
	select {
	case p.TaskCh <- task:
		return true
	default:
		// Queue is full, can choose to drop / log / count
		return false
	}
}

// StartChunkSubmitLoop status enum check + listen for cancel signal
func StartChunkSubmitLoop(
	ctx context.Context,
	chunks *util.SafeMap,
	workerPool *WorkerPool,
	uploadInfo base.UploadStruct,
	resubmit bool,
	resubmitIndexes map[string]*split.ChunkState,
	logPrefix string,
	logger *slog.Logger,
) {
	logger.Info("StartChunkSubmitLoop", slog.String("pre", logPrefix), "fileName", uploadInfo.File.NewFileName)
	chunks_ := chunks.GetAll()

	for key := range chunks_ {
		// Check context cancellation on each loop iteration, avoid invalid submissions
		select {
		case <-ctx.Done():
			logger.Info("StartChunkSubmitLoop exit: context canceled", slog.String("pre", logPrefix))
			return
		default:
		}

		var status ChunkStatus
		var index, objectName string
		var inFlight bool
		withChunk(chunks, key, func(c *split.ChunkState) {
			status, index, objectName, inFlight = ChunkStatus(c.Acked), c.Index, c.ObjectName, c.InFlight
		})

		// Use enum to check status
		if resubmit {
			if _, ok := resubmitIndexes[index]; !ok || status == ChunkStatusCompleted || inFlight {
				continue
			}
		} else {
			if status != ChunkStatusInit {
				continue
			}
		}

		// Only a chunk that is really about to be submitted pays the pacing
		// delay. Sleeping before the status check made a single expired chunk
		// cost ChunkSubmitDelay for every chunk of the file (400 chunks = 40s),
		// and on the resubmit path that stall ran inside ChunkEventLoop, so no
		// ChunkFinished event could be handled while it lasted.
		//
		// A resubmit skips the delay altogether: the chunk is already late, and
		// the worker queue back-pressures on its own.
		if !resubmit {
			select {
			case <-ctx.Done():
				logger.Info("StartChunkSubmitLoop exit: context canceled", slog.String("pre", logPrefix))
				return
			case <-time.After(ChunkSubmitDelay):
			}
		}

		task := ChunkTask{
			Ctx:        ctx,
			Index:      index,
			Chunks:     chunks,
			ObjectName: objectName,
			Upload:     uploadInfo,
			Pre:        logPrefix, // Assign logPrefix field
		}

		// Retry until submitted: dropping the task here would leave the chunk in Init
		// forever, and the timeout checker never emits events while any chunk is Init,
		// stalling the whole upload until the global timeout.
		for !workerPool.Submit(task) {
			logger.Warn("workerPool full, retry submit", slog.String("pre", logPrefix), "index", index)
			select {
			case <-ctx.Done():
				logger.Info("StartChunkSubmitLoop exit: context canceled", slog.String("pre", logPrefix))
				return
			case <-time.After(TaskSubmitRetryInterval):
			}
		}
	}
}

func NewFileOperateInterfaces(
	directMode bool,
	us base.UploadStruct,
	logPrefix string,
	logger *slog.Logger) base.FileOperateInterfaces {

	logger.Info("NewFileOperateInterfaces", slog.String("pre", logPrefix), slog.Any("us", us))
	fileOps := base.InitInterface(directMode, us, logPrefix, logger)

	return fileOps
}

// RunChunkedUpload is the core entry point: context propagation + unified cancel all goroutines
func RunChunkedUpload(
	directMode bool,
	fileSize int64,
	us base.UploadStruct,
	handler func(base.FileOperateInterfaces, ChunkTask, string, *rate.Limiter, bool, string, *slog.Logger) error,
	routing RoutingInfo,
	noSplitB bool,
	logPrefix string,
	logger *slog.Logger) error {

	logger.Info("RunChunkedUpload", slog.String("pre", logPrefix), slog.Any("us", us))
	start := time.Now()

	// Core fix 1: create cancelable context with global timeout (manage all goroutines)
	ctx, cancel := context.WithTimeout(context.Background(), UploadTimeout)
	defer func() {
		cancel() // Cancel context regardless of normal/abnormal exit
		logger.Info("Upload context canceled", slog.String("pre", logPrefix))
	}()

	// 1. Initialize interface
	fileOps := base.InitInterface(directMode, us, logPrefix, logger)

	// 3. Get actual file length
	var err error
	if fileSize <= 0 {
		if fileOps.GetFileSize == nil {
			logger.Info("GetFileSize is nil, use default implementation")
			return fmt.Errorf("%w: GetFileSize is nil", ErrInterfaceNotImplemented)
		}
		fileSize, err = fileOps.GetFileSize.GetFileSize(ctx, us.File.FileName, logPrefix, logger)
		if err != nil {
			logger.Error("Get file size failed", slog.String("pre", logPrefix), slog.Any("err", err))
			return fmt.Errorf("%w: %s", ErrFileSizeFailed, err.Error())
		}
	}
	logger.Info("Get file size success", slog.String("pre", logPrefix),
		slog.Int64("size", fileSize))

	// 4. Split file into chunks
	chunks := util.NewSafeMap()
	_, err = split.SplitFilebyRange(fileSize, us.File.FileStart, us.File.FileLength,
		us.File.FileName, us.File.NewFileName, noSplitB, chunks, logPrefix, logger)
	if err != nil {
		logger.Error("Split file failed", slog.String("pre", logPrefix), slog.Any("err", err))
		return fmt.Errorf("%w: %s", ErrChunkSplitFailed, err.Error())
	} else {
		logger.Info("Split file success", slog.String("pre", logPrefix), slog.Int64("size", fileSize))
	}

	//inMemory := false
	//if chunkSize >= ChunkSizeInMemory || uploadInfo.Source.SourceType == util.LocalDisk {
	//	inMemory = true
	//}
	//In-memory mode is enabled by default
	inMemory := true

	// Start periodic retransmission & check transfer completion
	// done carries the final result: nil on success, error on any failure
	done := make(chan error, 1)
	events := make(chan ChunkEvent, QueueBufferSize)
	// Start timeout checker (pass ctx with timeout)
	go StartChunkTimeoutChecker(ctx, chunks, CheckInterval, ChunkExpireTime, UploadTimeout, events, logPrefix, logger)

	// Start consumer, default one HTTP concurrency
	workerPool := NewWorkerPool(fileOps, QueueBufferSize, routing, handler, inMemory, logPrefix, logger)
	defer workerPool.Stop() // Core fix 2: terminate worker pool on exit

	// Events consumer (pass ctx with timeout)
	go ChunkEventLoop(ctx, fileOps, us, chunks, workerPool, events, done, inMemory, logPrefix, logger)

	// 4. Start chunk upload (pass ctx with timeout)
	go StartChunkSubmitLoop(ctx, chunks, workerPool, us, false, nil, logPrefix, logger)

	newFileName := us.File.NewFileName
	select {
	case err = <-done:
		if err != nil {
			logger.Error("Upload failed", slog.String("pre", logPrefix),
				slog.String("newFileName", newFileName), slog.Any("err", err))
			return fmt.Errorf("upload %s failed: %w", newFileName, err)
		}
		elapsed := time.Since(start)
		logger.Info("Function finished", slog.String("pre", logPrefix), slog.String("newFileName", newFileName),
			slog.Duration("elapsed", elapsed), slog.Int64("bytes", fileSize),
			slog.Float64("avgMbps", throughputMbps(fileSize, elapsed)))
	case <-ctx.Done():
		// Timeout/cancel triggered
		err = ctx.Err()
		if errors.Is(err, context.DeadlineExceeded) {
			// Log the realised throughput: a timeout caused by aggressive
			// throttling shows up as avgMbps pinned to the configured rate.
			elapsed := time.Since(start)
			logger.Warn("Timeout exit", slog.String("pre", logPrefix), slog.String("newFileName", newFileName),
				slog.Duration("elapsed", elapsed), slog.Int64("bytes", fileSize),
				slog.Float64("avgMbps", throughputMbps(fileSize, elapsed)))
			return fmt.Errorf("%w: %s", ErrUploadTimeout, newFileName)
		}
		logger.Info("Upload canceled", slog.String("pre", logPrefix), slog.Any("err", err))
		return fmt.Errorf("upload canceled: %w", err)
	}

	elapsed := time.Since(start)
	logger.Info("RunChunkedUpload finished", slog.String("pre", logPrefix), slog.String("newFileName", newFileName),
		slog.Duration("elapsed", elapsed), slog.Int64("bytes", fileSize),
		slog.Float64("avgMbps", throughputMbps(fileSize, elapsed)))
	return nil
}

// GetTransferReader context propagation
func GetTransferReader(
	ctx context.Context,
	fileOps base.FileOperateInterfaces,
	upload base.UploadStruct,
	start, length int64,
	objectName string,
	inMemory bool,
	logPrefix string,
	logger *slog.Logger,
) (io.ReadCloser, error) {

	select {
	case <-ctx.Done():
		err := fmt.Errorf("upload canceled before start: %w", ctx.Err())
		logger.Error("GetTransferReader canceled", slog.String("pre", logPrefix), slog.Any("err", err))
		return nil, err
	default:
	}

	var reader io.ReadCloser
	var err error
	if fileOps.DownloadFile == nil {
		logger.Error("DownloadFile is nil", slog.String("pre", logPrefix))
		return nil, fmt.Errorf("%w: DownloadFile is nil", ErrInterfaceNotImplemented)
	}
	reader, err = fileOps.DownloadFile.DownloadFile(ctx, upload.File.FileName, objectName,
		start, length, "", inMemory, logPrefix, logger)
	if err != nil {
		logger.Error("GetTransferReader failed", slog.String("pre", logPrefix), slog.Any("err", err))
		return nil, err
	}

	logger.Info("GetTransferReader success",
		slog.String("pre", logPrefix),
		slog.String("fileName", upload.File.FileName),
		slog.Int64("start", start),
		slog.Int64("length", length),
		slog.String("objectName", objectName))

	return reader, nil
}
