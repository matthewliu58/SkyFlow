package upload

import (
	"client-plugin/upload/base"
	"client-plugin/upload/split"
	"fmt"
	"log/slog"
	"time"

	"golang.org/x/time/rate"
)

func ProxyUpload(fileOps base.FileOperateInterfaces, task ChunkTask, hops string,
	rateLimiter *rate.Limiter, inMemory bool, logPrefix string, logger *slog.Logger) error {

	//todo internally trigger re-routing

	logger.Info("UploadProxyUpload", slog.String("pre", logPrefix), slog.Any("task", task))

	// First get the basic info of current chunk (avoid null pointer)
	chunkVal, ok := task.Chunks.Get(task.Index)
	if !ok {
		err := fmt.Errorf("chunk index %s not found in Chunks map", task.Index)
		logger.Error("get chunk failed", slog.String("pre", logPrefix), slog.Any("err", err))
		return err
	}
	chunk, _ := chunkVal.(*split.ChunkState)

	startTime := time.Now()
	var attempt int
	withChunk(task.Chunks, task.Index, func(c *split.ChunkState) {
		c.LastSend = startTime
		c.Acked = int(ChunkStatusTransferring)
		c.InFlight = true
		c.Attempt++
		attempt = c.Attempt
	})
	logger.Info("set chunk initial state", slog.String("pre", logPrefix), slog.String("index", task.Index),
		slog.Int("acked", int(ChunkStatusTransferring)))

	// Define defer function: set Acked to failure on error (fallback)
	var finalErr error
	defer func() {
		if finalErr != nil {
			stale := false
			withChunk(task.Chunks, task.Index, func(c *split.ChunkState) {
				if c.Attempt != attempt {
					stale = true // a newer attempt owns the chunk, keep its state
					return
				}
				c.LastSend = startTime
				c.Acked = int(ChunkStatusTransferFailed)
				c.InFlight = false
			})
			if stale {
				logger.Warn("stale attempt failed, state left to the current owner",
					slog.String("pre", logPrefix), slog.String("index", task.Index),
					slog.Int("attempt", attempt), slog.Any("err", finalErr))
				return
			}
			logger.Error("chunk transfer failed, marked as failed", slog.String("pre", logPrefix),
				slog.String("index", task.Index), slog.Any("err", finalErr))
		}
	}()

	// Get Reader (read source file)
	ctx := task.Ctx
	// Core fix 1: check if ctx is canceled first, avoid invalid operations
	select {
	case <-ctx.Done():
		finalErr = fmt.Errorf("ctx canceled before get reader: %w", ctx.Err())
		logger.Error("UploadProxyUpload canceled", slog.String("pre", logPrefix),
			slog.String("index", task.Index), slog.Any("err", finalErr))
		return finalErr
	default:
	}

	upload := task.Upload
	start := chunk.Offset
	length := chunk.Size
	reader, err := GetTransferReader(ctx, fileOps, upload, start, length, task.ObjectName, inMemory, logPrefix, logger)
	if err != nil {
		finalErr = err
		return finalErr
	}
	defer func() {
		if reader != nil {
			_ = reader.Close() // Ensure Reader is closed regardless of success/failure
		}
	}()

	// Upload to target
	select {
	case <-ctx.Done():
		finalErr = fmt.Errorf("ctx canceled before upload: %w", ctx.Err())
		logger.Error("UploadProxyUpload canceled", slog.String("pre", logPrefix),
			slog.String("index", task.Index), slog.Any("err", finalErr))
		return finalErr
	default:
	}

	if fileOps.UploadFile == nil {
		finalErr = fmt.Errorf("%w: UploadFile is nil", ErrInterfaceNotImplemented)
		logger.Error("UploadFile is nil", slog.String("pre", logPrefix))
		return finalErr
	}

	logger.Info("Download success, _Time", slog.String("pre", logPrefix), slog.String("objectName", task.ObjectName))
	// Time the transfer leg on its own: chunkMbps must reflect the throttled body,
	// not the reader setup above. With one shared bucket per path, N concurrent
	// workers each report roughly rate/N here — the average across chunks, or
	// avgMbps on the final summary line, is the number that must match the Rate.
	uploadStart := time.Now()
	err = fileOps.UploadFile.UploadFile(ctx, task.ObjectName, length, hops, rateLimiter, reader, inMemory, logPrefix, logger)
	if err != nil {
		logger.Error("UploadFile failed, _Time", slog.String("pre", logPrefix),
			slog.String("objectName", task.ObjectName), slog.Any("err", err),
			slog.Duration("elapsed", time.Since(uploadStart)), slog.Int64("bytes", length))
		finalErr = err
		return finalErr
	}
	uploadElapsed := time.Since(uploadStart)
	logger.Info("UploadFile success, _Time", slog.String("pre", logPrefix), slog.String("objectName", task.ObjectName),
		slog.Duration("elapsed", uploadElapsed), slog.Int64("bytes", length),
		slog.Float64("chunkMbps", throughputMbps(length, uploadElapsed)))

	// Final check before new status
	select {
	case <-ctx.Done():
		finalErr = fmt.Errorf("ctx canceled before update success state: %w", ctx.Err())
		logger.Error("UploadDirectUpload canceled", slog.String("pre", logPrefix),
			slog.String("index", task.Index), slog.Any("err", finalErr))
		return finalErr
	default:
	}

	stale := false
	withChunk(task.Chunks, task.Index, func(c *split.ChunkState) {
		if c.Attempt != attempt {
			stale = true // a newer attempt owns the chunk, keep its state
			return
		}
		c.LastSend = startTime
		c.Acked = int(ChunkStatusCompleted)
		c.InFlight = false
	})
	if stale {
		logger.Warn("stale attempt succeeded, state left to the current owner",
			slog.String("pre", logPrefix), slog.String("index", task.Index), slog.Int("attempt", attempt))
		return nil
	}
	logger.Info("Chunk transfer success", slog.String("pre", logPrefix), slog.String("index", task.Index),
		slog.Duration("elapsed", time.Since(startTime)), slog.Int64("bytes", length),
		slog.Float64("chunkMbps", throughputMbps(length, uploadElapsed)))
	logger.Info("UploadProxyUpload success", slog.String("pre", logPrefix), slog.String("index", task.Index))
	return nil
}
