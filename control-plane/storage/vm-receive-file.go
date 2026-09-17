package storage

import (
	model "control-plane/model"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	expireTime = 5
)

// -------------------------- Storage abstraction interface (unchanged) --------------------------
type Storage interface {
	Save(report *model.VMReport, pre string) (string, error)
	Put(report *model.VMReport, pre string) (string, error)
	Get(vmID, pre string) (*model.VMReport, error)
	// New: Get all stored VM reports
	GetAll(logPre string) ([]*model.VMReport, error)
	// New: Close storage (stop cleanup goroutine)
	Close()
}

// -------------------------- File storage implementation (fully rewritten) --------------------------
type FileStorage struct {
	storageDir     string        // Storage root directory
	mu             sync.RWMutex  // RWMutex for concurrent safety
	cleanupTicker  *time.Ticker  // Ticker for periodic expired file cleanup
	expireDuration time.Duration // File expiration duration (default 5 minutes)
	done           chan struct{} // Signal channel to stop the cleanup goroutine
	closeOnce      sync.Once     // Ensure Close is idempotent (avoid double close panic)
	l              *slog.Logger
}

func NewFileStorage(storageDir string, expireMinutes int, pre string, l *slog.Logger) (*FileStorage, error) {
	// Create storage directory
	if err := os.MkdirAll(storageDir, 0755); err != nil {
		return nil, fmt.Errorf("failed to create storage directory: %w", err)
	}

	// Set expiration duration (default 5 minutes)
	expireDur := expireTime * time.Minute
	if expireMinutes > 0 {
		expireDur = time.Duration(expireMinutes) * time.Minute
	}

	fs := &FileStorage{
		storageDir:     storageDir,
		expireDuration: expireDur,
		cleanupTicker:  time.NewTicker(1 * time.Minute), // Clean up every minute
		done:           make(chan struct{}),
		l:              l,
	}

	// Start background cleanup goroutine
	go fs.startCleanupWorker(pre)

	return fs, nil
}

// Put stores VM report data (creates new file, doesn't overwrite)
// File naming: VMID_timestamp(milliseconds).json
func (fs *FileStorage) Put(report *model.VMReport, pre string) (string, error) {
	// Parameter validation
	if report == nil || report.VMID == "" {
		return "", errors.New("VMReport cannot be nil and VMID must not be empty")
	}

	fs.mu.Lock()
	defer fs.mu.Unlock()

	// Generate unique filename (millisecond timestamp avoids conflicts)
	timestamp := strconv.FormatInt(time.Now().UnixMilli(), 10)
	fileName := fmt.Sprintf("%s_%s.json", report.VMID, timestamp)
	filePath := filepath.Join(fs.storageDir, fileName)
	// Temporary file path (prevent file corruption on write failure)
	tmpFilePath := fmt.Sprintf("%s.tmp_%d", filePath, time.Now().UnixNano())

	// Serialize to JSON (formatted output)
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return "", fmt.Errorf("JSON serialization failed: %w", err)
	}
	fs.l.Info("put file data", slog.String("pre", pre), slog.String("data", string(data)))

	// Write to temporary file (permission 0644)
	if err := os.WriteFile(tmpFilePath, data, 0644); err != nil {
		return "", fmt.Errorf("failed to write temporary file: %w", err)
	}

	// Atomic rename (ensure file integrity)
	if err := os.Rename(tmpFilePath, filePath); err != nil {
		_ = os.Remove(tmpFilePath) // Clean up temporary file
		return "", fmt.Errorf("failed to rename file: %w", err)
	}

	return report.ReportID, nil
}

// Get reads latest report data by VMID
// Logic: iterate VMID-related files, sort by timestamp and pick the latest
func (fs *FileStorage) Get(vmID, pre string) (*model.VMReport, error) {
	if vmID == "" {
		return nil, errors.New("VMID cannot be empty")
	}

	fs.mu.RLock()
	defer fs.mu.RUnlock()

	// Iterate all VMID-related files in directory
	files, err := os.ReadDir(fs.storageDir)
	if err != nil {
		return nil, fmt.Errorf("failed to read storage directory: %w", err)
	}

	var latestFile os.DirEntry
	var latestTimestamp int64 = -1

	// Filter VMID-related files and find the latest
	for _, file := range files {
		if file.IsDir() {
			continue
		}

		name := file.Name()
		// Matching rule: VMID_number.json
		//if len(name) < len(vmID)+2 || !filepath.HasSuffix(name, ".json") {
		//	continue
		//}

		// Split filename: VMID_timestamp.json
		prefix := fmt.Sprintf("%s_", vmID)
		if !filepath.HasPrefix(name, prefix) {
			continue
		}

		// Extract timestamp
		timestampStr := name[len(prefix) : len(name)-5] // Remove .json suffix
		timestamp, err := strconv.ParseInt(timestampStr, 10, 64)
		if err != nil {
			continue // Skip invalid format files
		}

		// Record latest file
		if timestamp > latestTimestamp {
			latestTimestamp = timestamp
			latestFile = file
		}
	}

	// No matching file
	if latestFile == nil {
		return nil, fmt.Errorf("report file for VM[%s] does not exist", vmID)
	}

	// Read latest file
	filePath := filepath.Join(fs.storageDir, latestFile.Name())
	data, err := os.ReadFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("failed to read file: %w", err)
	}

	// Deserialize
	var report model.VMReport
	if err := json.Unmarshal(data, &report); err != nil {
		return nil, fmt.Errorf("JSON deserialization failed: %w", err)
	}

	return &report, nil
}

// Save is API-compatible wrapper (internally calls Put)
func (fs *FileStorage) Save(report *model.VMReport, pre string) (string, error) {
	return fs.Put(report, pre)
}

// Close stops storage (stop periodic cleanup). Idempotent.
func (fs *FileStorage) Close() {
	fs.closeOnce.Do(func() {
		if fs.cleanupTicker != nil {
			fs.cleanupTicker.Stop()
		}
		if fs.done != nil {
			close(fs.done)
		}
	})
}

// -------------------------- Private methods: expired file cleanup --------------------------
// startCleanupWorker starts background cleanup goroutine.
// Exits cleanly when Close() closes the done channel.
func (fs *FileStorage) startCleanupWorker(pre string) {
	defer fs.cleanupTicker.Stop()

	for {
		select {
		case <-fs.cleanupTicker.C:
			if err := fs.cleanupExpiredFiles(pre); err != nil {
				fs.l.Error("failed to cleanup expired files", slog.String("pre", pre), slog.Any("err", err))
			}
		case <-fs.done:
			return
		}
	}
}

// cleanupExpiredFiles cleans up expired files.
// Uses the write lock so concurrent Get/GetAll reads are excluded while deleting.
func (fs *FileStorage) cleanupExpiredFiles(pre string) error {
	fs.mu.Lock()
	defer fs.mu.Unlock()

	files, err := os.ReadDir(fs.storageDir)
	if err != nil {
		return fmt.Errorf("failed to read directory: %w", err)
	}

	expireTime := time.Now().Add(-fs.expireDuration)

	// Iterate and delete expired files
	for _, file := range files {
		if file.IsDir() {
			continue
		}

		// Only process JSON files
		//if !filepath.HasSuffix(file.Name(), ".json") {
		//	continue
		//}

		// Get file modification time
		fileInfo, err := file.Info()
		if err != nil {
			fs.l.Error("failed to get file info", slog.String("pre", pre),
				slog.String("fileName", file.Name()), slog.Any("err", err))
			continue
		}

		// Check if expired
		if fileInfo.ModTime().Before(expireTime) {
			filePath := filepath.Join(fs.storageDir, file.Name())
			if err := os.Remove(filePath); err != nil {
				fs.l.Error("failed to delete expired file", slog.String("pre", pre),
					slog.String("filePath", filePath), slog.Any("err", err))
			} else {
				fs.l.Info("cleaned up expired file", slog.String("pre", pre),
					slog.String("filePath", filePath))
			}
		}
	}

	return nil
}

// GetAll reads the latest VM report for each VM from the storage directory.
// Because Put appends a new file per snapshot (never overwriting), historical
// snapshots accumulate until expiry. GetAll deduplicates by VMID on CollectTime so
// aggregation sees exactly one (latest) report per VM, not every stored snapshot.
func (fs *FileStorage) GetAll(logPre string) ([]*model.VMReport, error) {
	// Add read lock for concurrent safety
	fs.mu.RLock()
	defer fs.mu.RUnlock()

	// Read all files in directory
	files, err := os.ReadDir(fs.storageDir)
	if err != nil {
		return nil, fmt.Errorf("failed to read directory: %w", err)
	}

	// Deduplicate by VMID, keeping only the latest report per VM
	latestByVM := make(map[string]*model.VMReport)
	for _, file := range files {
		if file.IsDir() {
			continue
		}
		// Only process JSON files (skip transient .tmp files)
		if !strings.HasSuffix(file.Name(), ".json") {
			continue
		}

		// Read file content
		filePath := filepath.Join(fs.storageDir, file.Name())
		data, err := os.ReadFile(filePath)
		if err != nil {
			fs.l.Warn("failed to read file content, skipping", slog.String("pre", logPre),
				slog.String("file_name", file.Name()))
			continue
		}

		// Deserialize JSON to VMReport
		var report model.VMReport
		if err := json.Unmarshal(data, &report); err != nil {
			fs.l.Warn("JSON deserialization failed, skipping", slog.String("pre", logPre),
				slog.String("file_name", file.Name()))
			continue
		}

		// Use report.VMID as the dedup key (fallback to filename if empty)
		vmID := report.VMID
		if vmID == "" {
			vmID = file.Name()
		}
		if existing, ok := latestByVM[vmID]; !ok || report.CollectTime.After(existing.CollectTime) {
			r := report
			latestByVM[vmID] = &r
		}
	}

	// Build result slice from deduplicated latest reports
	reports := make([]*model.VMReport, 0, len(latestByVM))
	for _, r := range latestByVM {
		reports = append(reports, r)
	}

	return reports, nil
}
