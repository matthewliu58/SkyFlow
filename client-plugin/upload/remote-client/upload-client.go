package remoteclient

import (
	"bytes"
	"client-plugin/ratelimit"
	"client-plugin/util"
	"context"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"

	"golang.org/x/time/rate"
)

type Upload struct {
	serverURL    string // API address (e.g., http://127.0.0.1:8080/api/v1/chunk/upload)
	localBaseDir string // Chunk file directory
}

// NewUpload Initialize new Upload struct following unified style
func NewUpload(
	serverURL, localBaseDir string,
	logPrefix string, // Log prefix (keep consistent with previous)
	logger *slog.Logger, // Log instance (keep consistent with previous)
) *Upload {
	u := &Upload{
		serverURL:    serverURL,
		localBaseDir: localBaseDir,
	}
	// Same log printing logic as other init functions
	logger.Info("NewUpload", slog.String("pre", logPrefix), slog.Any("Upload", *u))
	return u
}

// UploadFileChunk Upload single chunk file to ChunkUploadHandler API (supports local file/in-memory streaming dual mode)
// Core change: add inMemory and dataReader params, keep rest unchanged
// Parameter description (original param order unchanged, 2 new params added at the end):
//
//	req: Chunk upload request params
//	logPrefix: Log prefix
//	logger: Log object
//	inMemory: NEW! true=in-memory streaming upload (read from dataReader), false=local file upload (original logic)
//	dataReader: NEW! Data source Reader when inMemory=true (e.g., SSH/GCS Reader)
func (u *Upload) UploadFile(
	ctx context.Context,
	objectName string,
	contentLength int64,
	hops string,
	rateLimiter *rate.Limiter,
	reader io.ReadCloser,
	inMemory bool, // New: in-memory mode switch
	logPrefix string,
	logger *slog.Logger,
) error {

	logger.Info("UploadFileChunk", slog.String("pre", logPrefix), slog.Bool("inMemory", inMemory))

	finalFileName := objectName // 最终合并后的文件名（对应 X-File-Name）
	chunkName := objectName     // 当前分片名称（对应 X-Chunk-Name）
	dataReader := reader

	// Check ctx cancellation only before upload starts (avoid invalid upload)
	select {
	case <-ctx.Done():
		err := fmt.Errorf("upload canceled before start: %w", ctx.Err())
		logger.Error("UploadToGCSbyClient canceled", slog.String("pre", logPrefix), slog.Any("err", err))
		return err
	default:
	}

	// 2. Mode detection: inMemory=true -> in-memory streaming; false -> local file upload (original logic)
	var fileReader io.Reader
	var err error

	if inMemory {
		// In-memory mode: use passed reader directly
		if dataReader == nil {
			return fmt.Errorf("dataReader cannot be nil in in-memory mode")
		}
		fileReader = dataReader
		logger.Info("Upload chunk using in-memory streaming", slog.String("pre", logPrefix), slog.String("ChunkName", chunkName))
	} else {
		// Local file mode: preserve original logic completely
		// 2.1 Build full chunk file path (handle Linux path separator)
		chunkFilePath := filepath.Join(u.localBaseDir, chunkName)
		chunkFilePath = filepath.Clean(chunkFilePath)

		// 2.2 Validate LocalBaseDir (create if not exists)
		if err := os.MkdirAll(u.localBaseDir, 0755); err != nil {
			return fmt.Errorf("failed to create chunk storage directory %s: %w", u.localBaseDir, err)
		}

		// 2.3 Validate chunk file exists and is readable
		fileInfo, err := os.Stat(chunkFilePath)
		if err != nil {
			if os.IsNotExist(err) {
				return fmt.Errorf("chunk file does not exist: %s", chunkFilePath)
			}
			return fmt.Errorf("failed to get chunk file info: %w", err)
		}
		if fileInfo.IsDir() {
			return fmt.Errorf("%s is a directory, not a chunk file", chunkFilePath)
		}
		if fileInfo.Size() == 0 {
			return fmt.Errorf("chunk file %s is empty", chunkFilePath)
		}

		// 2.4 Open local chunk file (read-only mode)
		file, err := os.Open(chunkFilePath)
		if err != nil {
			return fmt.Errorf("failed to open chunk file %s (check file permissions): %w", chunkFilePath, err)
		}
		defer file.Close() // Close file in local mode
		fileReader = file

		logger.Info("Upload chunk using local file", slog.String("pre", logPrefix), slog.String("chunkFilePath", chunkFilePath))
	}

	// Throttle the source reader when a limiter is provided (nil = unthrottled).
	// The multipart body is buffered before the POST, so pacing this copy
	// still paces the whole upload pipeline.
	fileReader = wrapUploadBody(ctx, fileReader, rateLimiter)

	// 3. Build multipart/form-data request body (support both modes)
	bodyBuf := &bytes.Buffer{}
	bodyWriter := multipart.NewWriter(bodyBuf)

	// 3.1 Add file field (field name must be "file", match server)
	fileWriter, err := bodyWriter.CreateFormFile("file", chunkName)
	if err != nil {
		return fmt.Errorf("failed to create file form field: %w", err)
	}

	// 3.2 Stream write file content (shared by both modes, avoid loading large files to memory)
	if _, err := io.Copy(fileWriter, fileReader); err != nil {
		return fmt.Errorf("failed to write file content: %w", err)
	}

	// 3.3 Close multipart writer (generate end boundary)
	if err := bodyWriter.Close(); err != nil {
		return fmt.Errorf("failed to close request body writer: %w", err)
	}

	// 4. Build HTTP POST request (preserve original logic)
	// Bound by the caller's context: with no client-side total timeout, the
	// context is the only thing that can cancel a stuck upload.
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, u.serverURL, bodyBuf)
	if err != nil {
		return fmt.Errorf("failed to create HTTP request: %w", err)
	}

	// 5. Set request headers (match server requirements, preserve original logic)
	httpReq.Header.Set("Content-Type", bodyWriter.FormDataContentType())
	httpReq.Header.Set(util.HeaderFileName, finalFileName)
	httpReq.Header.Set(util.HeaderChunkName, chunkName)

	// 6. Configure HTTP client (adapt to Linux keep-alive/timeout, preserve original logic)
	// No http.Client.Timeout: it bounds the whole request including the body,
	// so a healthy 512 MiB chunk upload would be aborted mid-transfer. The body
	// is bounded by the request context (UploadTimeout) and by a per-socket
	// stall budget, so a server that stops reading data still fails fast.
	client := util.NewStreamingHTTPClient(util.StreamStallTimeout)

	// 7. Send request (preserve original logic)
	resp, err := client.Do(httpReq)
	if err != nil {
		return fmt.Errorf("failed to send request to %s: %w", u.serverURL, err)
	}
	// Without a client-side total timeout an unclosed body would pin the
	// connection forever, so every path must close it.
	defer resp.Body.Close()

	// 8. Validate response status code (preserve original logic, enhanced error troubleshooting)
	if resp.StatusCode != http.StatusOK {
		respBody, readErr := io.ReadAll(resp.Body)
		if readErr != nil {
			respBody = []byte("failed to read error response")
		}
		return fmt.Errorf("API returned error: status code %d, content: %s", resp.StatusCode, string(respBody))
	}

	return nil
}

// wrapUploadBody applies rate limiting when a limiter is provided.
// It must never return nil for a non-nil source, otherwise the multipart
// body silently carries an empty file part.
func wrapUploadBody(ctx context.Context, r io.Reader, rateLimiter *rate.Limiter) io.Reader {
	if rateLimiter != nil {
		return ratelimit.NewRateLimitedReader(ctx, r, rateLimiter)
	}
	return r
}
