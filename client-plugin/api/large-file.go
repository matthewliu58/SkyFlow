package api

import (
	"bytes"
	"client-plugin/upload"
	"client-plugin/upload/base"
	"client-plugin/util"
	"context"
	"encoding/json"
	"fmt"
	"io/ioutil"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

// LargeFileUploadTimeout bounds the WHOLE multi-node transfer (fan-out wait
// plus final compose). It is a var so tests can shrink it; 30 minutes leaves
// headroom for GB-scale files that the old 5-minute budget could not fit.
var LargeFileUploadTimeout = 30 * time.Minute

// nodePort is the port every proxy/client node listens on. A variable (not a
// constant) so tests can redirect tasks to an ephemeral fake node.
var nodePort = "8080"

type VM struct {
	IP     string `json:"ip" form:"ip"`
	Weight int64  `json:"weight" form:"weight"`
}

type LargeFile struct {
	VMs    []VM              `json:"vms" form:"vms"`
	Upload base.UploadStruct `json:"upload" form:"upload"`
}

func V1ProxyLargeUploadHandler(logger *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		// Generate unique request ID for log tracking
		logPrefix := util.GenerateRandomLetters(5)
		logger.Info("V1ProxyLargeUploadHandler start", slog.String("pre", logPrefix))
		handleLargeUpload(c, false, logPrefix, logger)
		logger.Info("V1ProxyLargeUploadHandler end", slog.String("pre", logPrefix))
	}
}

func V1ClientLargeUploadHandler(logger *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		// Generate unique request ID for log tracking
		logPrefix := util.GenerateRandomLetters(5)
		logger.Info("V1ClientLargeUploadHandler start", slog.String("pre", logPrefix))
		handleLargeUpload(c, true, logPrefix, logger)
		logger.Info("V1ClientLargeUploadHandler end", slog.String("pre", logPrefix))
	}
}

func handleLargeUpload(c *gin.Context, directMode bool, logPrefix string, logger *slog.Logger) {

	logger.Info("Start processing upload logic", slog.String("pre", logPrefix), slog.Any("client", directMode))

	// 1. Parse request headers and body, build basic upload info
	largeFile, err := ParseHeadersAndBuildUploadInfo_(c, logPrefix, logger)
	if err != nil {
		return // Error already handled inside ParseHeadersAndBuildUploadInfo with response returned
	}
	up := largeFile.Upload
	// Local-disk sources default to the configured base dir, mirroring the
	// single-file handler; without this the coordinator's GetFileSize would
	// look in the wrong directory when the request omits proxy.local_dir.
	if up.Source.Type == util.LocalDisk && up.Proxy.LocalDir == "" {
		up.Proxy.LocalDir = LocalBaseDir
	}
	fileOps := upload.NewFileOperateInterfaces(directMode, up, logPrefix, logger)

	// Compose may take much longer than the size query; align with the node
	// upload timeout instead of a short 10s budget.
	ctx, cancel := context.WithTimeout(context.Background(), LargeFileUploadTimeout)
	defer func() {
		cancel() // Cancel context on both normal and abnormal exit
		logger.Info("Large upload context canceled", slog.String("pre", logPrefix))
	}()

	if fileOps.GetFileSize == nil {
		err := fmt.Errorf("GetFileSize is nil")
		logger.Error("GetFileSize is nil", slog.String("pre", logPrefix), slog.String("error", err.Error()))
		handleError(c, logger, logPrefix, http.StatusInternalServerError, "GetFileSize is nil", err)
		return // Added return, original code was missing return which would continue execution
	}
	l, err := fileOps.GetFileSize.GetFileSize(ctx, up.File.FileName, logPrefix, logger)
	if err != nil {
		handleError(c, logger, logPrefix, http.StatusInternalServerError, "GetFileSize failed", err)
		return
	} else {
		logger.Info("GetFileSize success", slog.String("pre", logPrefix), slog.Int64("size", l))
	}

	// Pass the resolved copy (up) so fan-out tasks inherit the backfilled
	// local_dir as well.
	list, err := ProcessLargeFileUpload(ctx, directMode, LargeFile{VMs: largeFile.VMs, Upload: up}, l, logPrefix, logger)
	if err != nil {
		handleError(c, logger, logPrefix, http.StatusInternalServerError, "ProcessLargeFileUpload failed", err)
		return
	} else {
		logger.Info("ProcessLargeFileUpload success", slog.String("pre", logPrefix), slog.Any("list", list))
	}

	// Always compose: even a single chunk must be renamed from its part name
	// to the final object name (compose implementations handle the 1-part case).
	if len(list) > 0 {
		list = util.SortPartStrings(list)
		if fileOps.ComposeFile == nil {
			err := fmt.Errorf("ComposeFile is nil")
			logger.Error("ComposeFile is nil", slog.String("pre", logPrefix), slog.String("error", err.Error()))
			handleError(c, logger, logPrefix, http.StatusInternalServerError, "ComposeFile is nil", err)
			return // Added return, original code was missing return which would continue execution
		}
		// Merge into the destination name: chunks are named after NewFileName,
		// consistent with ChunkEventLoop in the normal upload flow.
		// The merge gets its own clock: LargeFileUploadTimeout is spent on the
		// fan-out transfer, and a merge that starts with seconds to spare must
		// not fail after all the bandwidth was paid for.
		mergeCtx, cancelMerge := util.NewMergeContext(ctx)
		defer cancelMerge()
		err := fileOps.ComposeFile.ComposeFile(mergeCtx, up.File.NewFileName, list, logPrefix, logger)
		if err != nil {
			handleError(c, logger, logPrefix, http.StatusInternalServerError, "ComposeFile failed", err)
			return
		}
	}
	logger.Info("handleLargeUpload finished", slog.String("pre", logPrefix))
	c.JSON(http.StatusOK, gin.H{"status": "success", "data": list})
}

func ParseHeadersAndBuildUploadInfo_(c *gin.Context, logPrefix string, logger *slog.Logger) (LargeFile, error) {

	logger.Info("Start parsing upload info", slog.String("pre", logPrefix))

	var req LargeFile
	if err := c.ShouldBindJSON(&req); err != nil {
		errMsg := fmt.Sprintf("Failed to parse request body: %v", err)
		logger.Error(errMsg, slog.String("pre", logPrefix))
		c.JSON(http.StatusBadRequest, gin.H{"error": errMsg})
		return LargeFile{}, fmt.Errorf("%s", errMsg)
	}

	logger.Info("ParseHeadersAndBuildUploadInfo_", slog.String("pre", logPrefix), slog.Any("req", req))
	return req, nil
}

// Function returns: []string (split file name list), error
func ProcessLargeFileUpload(ctx context.Context, directMode bool, largeFile LargeFile, size int64, logPrefix string, logger *slog.Logger) ([]string, error) {
	// Store split file name list
	var splitFileNames []string

	// 1. Basic parameter validation
	logger.Info("starting large file chunk upload processing",
		slog.String("pre", logPrefix),
		slog.String("func", "ProcessLargeFileUpload"),
	)

	if len(largeFile.VMs) == 0 {
		err := fmt.Errorf("no available VM nodes")
		logger.Error("parameter validation failed",
			slog.String("pre", logPrefix),
			slog.String("func", "ProcessLargeFileUpload"),
			slog.String("error", err.Error()),
		)
		return nil, err
	}

	file := largeFile.Upload.File
	if file.FileStart < 0 || file.FileStart >= size {
		return nil, fmt.Errorf("file_start(%d) out of range for file size(%d)", file.FileStart, size)
	}
	if file.FileLength <= 0 {
		// "Rest of the file" starts at FileStart, not at 0: using the full
		// size here would push the last VM's range past EOF and fail its split.
		file.FileLength = size - file.FileStart
		logger.Info("file length not positive, using remaining bytes from file_start",
			slog.String("pre", logPrefix),
			slog.String("func", "ProcessLargeFileUpload"),
			slog.Int64("file_length", file.FileLength),
		)
	}

	// 2. Calculate total weight and bytes per VM
	totalWeight := int64(0)
	for _, vm := range largeFile.VMs {
		if vm.Weight < 0 {
			return nil, fmt.Errorf("VM weight cannot be negative (ip=%s, weight=%d)", vm.IP, vm.Weight)
		}
		totalWeight += vm.Weight
	}
	logger.Info("VM total weight calculation complete",
		slog.String("pre", logPrefix),
		slog.String("func", "ProcessLargeFileUpload"),
		slog.Int64("total_weight", totalWeight),
	)

	if totalWeight == 0 {
		err := fmt.Errorf("total weight of all VMs cannot be 0")
		logger.Error("weight validation failed",
			slog.String("pre", logPrefix),
			slog.String("func", "ProcessLargeFileUpload"),
			slog.String("error", err.Error()),
		)
		return nil, err
	}

	// 3. Calculate chunks (round to ensure total length consistency)
	var offset int64 = file.FileStart
	fileEnd := file.FileStart + file.FileLength
	// Slice instead of a map keyed by IP: duplicate IPs must not silently drop
	// tasks, and submission order stays deterministic.
	type vmTask struct {
		ip   string
		task base.UploadStruct
	}
	var vmTasks []vmTask

	for i, vm := range largeFile.VMs {
		remaining := fileEnd - offset
		if remaining <= 0 {
			break // File fully covered by earlier VMs
		}

		// Calculate bytes allocated to current VM (rounded)
		allocatedLength := (file.FileLength*vm.Weight + totalWeight/2) / totalWeight

		// Last VM handles remaining bytes; cap any rounded overshoot so the
		// final VM never gets a negative length.
		if i == len(largeFile.VMs)-1 || allocatedLength > remaining {
			allocatedLength = remaining
		}
		if allocatedLength <= 0 {
			continue // Zero-weight VM or nothing left to assign
		}

		// Build current VM's upload struct
		uploadTask := largeFile.Upload
		uploadTask.File.FileStart = offset
		uploadTask.File.FileLength = allocatedLength

		// Generate chunk file name (".part.N" so util.SortPartStrings can order
		// it numerically at merge time)
		splitFileName := fmt.Sprintf("%s.part.%d", file.NewFileName, i)
		uploadTask.File.NewFileName = splitFileName
		// Add chunk file name to list
		splitFileNames = append(splitFileNames, splitFileName)

		vmTasks = append(vmTasks, vmTask{ip: vm.IP, task: uploadTask})
		logger.Info("VM chunk calculation complete",
			slog.String("pre", logPrefix),
			slog.String("func", "ProcessLargeFileUpload"),
			slog.String("vm_ip", vm.IP),
			slog.String("new_file_name", splitFileName),
		)

		offset += allocatedLength
	}

	// 4. Send requests concurrently and wait for all results
	var wg sync.WaitGroup
	var mu sync.Mutex
	var errs []error

	logger.Info("starting concurrent upload requests",
		slog.String("pre", logPrefix),
		slog.String("func", "ProcessLargeFileUpload"),
		slog.Int("task_count", len(vmTasks)),
		slog.Duration("timeout", LargeFileUploadTimeout),
	)

	for _, vt := range vmTasks {
		wg.Add(1)
		go func(ip string, task base.UploadStruct) {
			defer wg.Done()

			// Construct request URL
			url := fmt.Sprintf("http://%s:%s/api/v1/proxy/upload", ip, nodePort)
			if directMode {
				url = fmt.Sprintf("http://%s:%s/api/v1/client/upload", ip, nodePort)
			}

			// Serialize upload struct to JSON
			jsonData, err := json.Marshal(task)
			if err != nil {
				mu.Lock()
				finalErr := fmt.Errorf("failed to serialize task (%s): %v", ip, err)
				errs = append(errs, finalErr)
				mu.Unlock()
				logger.Error("task serialization failed",
					slog.String("pre", logPrefix),
					slog.String("func", "ProcessLargeFileUpload"),
					slog.String("vm_ip", ip),
					slog.String("error", finalErr.Error()),
				)
				return
			}

			// Bind the request to the handler context so the overall timeout
			// actually cancels in-flight node requests instead of leaking them.
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewBuffer(jsonData))
			if err != nil {
				mu.Lock()
				finalErr := fmt.Errorf("failed to create request (%s): %v", ip, err)
				errs = append(errs, finalErr)
				mu.Unlock()
				logger.Error("create request failed",
					slog.String("pre", logPrefix),
					slog.String("func", "ProcessLargeFileUpload"),
					slog.String("vm_ip", ip),
					slog.String("error", finalErr.Error()),
				)
				return
			}

			req.Header.Set("Content-Type", "application/json")
			req.Header.Set(util.HeaderPre, logPrefix)
			//token, err := util.GetGCPShortToken(context.Background(), config.Current.GCPServiceAccount, logPrefix, logger)
			//if err != nil {
			//	mu.Lock()
			//	finalErr := fmt.Errorf("failed to get GCP short token (%s): %v", ip, err)
			//	errs = append(errs, finalErr)
			//	return
			//}
			//req.Header.Set("Authorization", "Bearer "+token)

			logger.Info("upload request ready to send", slog.String("pre", logPrefix), slog.Time("time", time.Now()))

			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				mu.Lock()
				finalErr := fmt.Errorf("failed to send request (%s): %v", ip, err)
				errs = append(errs, finalErr)
				mu.Unlock()
				logger.Error("HTTP request send failed",
					slog.String("pre", logPrefix),
					slog.String("func", "ProcessLargeFileUpload"),
					slog.String("vm_ip", ip),
					slog.String("error", finalErr.Error()),
				)
				return
			}
			defer resp.Body.Close()

			// Core check: whether HTTP status code is 200 (http.StatusOK)
			if resp.StatusCode != http.StatusOK {
				mu.Lock()
				finalErr := fmt.Errorf("node response status abnormal (%s): %d", ip, resp.StatusCode)
				errs = append(errs, finalErr)
				mu.Unlock()
				logger.Error("VM response status abnormal",
					slog.String("pre", logPrefix),
					slog.String("func", "ProcessLargeFileUpload"),
					slog.String("vm_ip", ip),
					slog.Int("response_status", resp.StatusCode),
					slog.String("error", finalErr.Error()),
				)
				return
			}

			// Read response body (only handle read failure, don't print content)
			_, err = ioutil.ReadAll(resp.Body)
			if err != nil {
				mu.Lock()
				finalErr := fmt.Errorf("failed to read response (%s): %v", ip, err)
				errs = append(errs, finalErr)
				mu.Unlock()
				logger.Error("response body read failed",
					slog.String("pre", logPrefix),
					slog.String("func", "ProcessLargeFileUpload"),
					slog.String("vm_ip", ip),
					slog.String("error", finalErr.Error()),
				)
				return
			}

			logger.Info("VM upload request processed successfully",
				slog.String("pre", logPrefix),
				slog.String("func", "ProcessLargeFileUpload"),
				slog.String("vm_ip", ip),
			)
		}(vt.ip, vt.task)
	}

	// Wait logic with timeout
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		// All goroutines completed normally
	case <-time.After(LargeFileUploadTimeout):
		// Timeout triggered. Workers may still be appending to errs under mu,
		// so do NOT touch errs here; just return the error. The caller's
		// deferred cancel aborts the in-flight node requests bound to ctx.
		finalErr := fmt.Errorf("upload task timed out (timeout: %v), some VMs may not have completed", LargeFileUploadTimeout)
		logger.Error("upload task timed out",
			slog.String("pre", logPrefix),
			slog.String("func", "ProcessLargeFileUpload"),
			slog.Duration("timeout", LargeFileUploadTimeout),
			slog.String("error", finalErr.Error()),
		)
		return nil, finalErr
	}

	if len(errs) <= 0 {
		logger.Info("all VM upload requests completed successfully",
			slog.String("pre", logPrefix),
			slog.String("func", "ProcessLargeFileUpload"),
			slog.Any("split_file_names", splitFileNames),
		)
		return splitFileNames, nil
	}

	logger.Error("partial VM upload requests failed",
		slog.String("pre", logPrefix),
		slog.String("func", "ProcessLargeFileUpload"),
		slog.Any("error", errs),
		slog.Any("split_file_names", splitFileNames),
	)
	return nil, fmt.Errorf("partial VM upload failures: %d nodes failed", len(errs))
}
