package queue

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/shirou/gopsutil/v3/process"
)

const (
	BufferSize = 64
	// WarningLevelStall warns when the blocked-write fraction exceeds this.
	WarningLevelStall = 0.6
	// StallThreshold: a Write call taking at least this long counts as blocked
	// (downstream backpressure). Healthy writes return in microseconds.
	StallThreshold = 50 * time.Millisecond
	// AggregateInterval is the fixed period of the background aggregator. It is
	// deliberately independent of how often /queueInfo is polled.
	AggregateInterval = 10 * time.Second
)

// Backpressure counters. stall/write/bytes are plain atomics; the active
// transfer integral is maintained under mu so start/stop pairs stay consistent.
var (
	mu             sync.Mutex
	active         int64
	activeIntegral int64 // Σ active × elapsed ns (transfer-time, incl. in-flight)
	lastChange     int64 // UnixNano of the last active change / flush

	stallNanos int64 // Σ duration of blocked Write calls
	writeNanos int64 // Σ duration of all Write calls (diagnostic)
	bytesOut   int64 // Σ bytes written to peers (both directions)
)

// flushActiveLocked accrues active × elapsed into the integral. Caller holds mu.
func flushActiveLocked(now int64) {
	if lastChange != 0 {
		activeIntegral += active * (now - lastChange)
	}
	lastChange = now
}

// TransferStart marks the beginning of a forwarded request. It covers the
// WHOLE forwarding lifetime (the upload body streams inside client.Do), not
// just the response copy.
func TransferStart() {
	mu.Lock()
	flushActiveLocked(time.Now().UnixNano())
	active++
	mu.Unlock()
}

// TransferEnd marks the end of a forwarded request.
func TransferEnd() {
	mu.Lock()
	flushActiveLocked(time.Now().UnixNano())
	active--
	mu.Unlock()
}

// RecordWrite accounts one Write call on a peer connection: bytes, total
// duration and, when blocked beyond StallThreshold, stall duration.
func RecordWrite(d time.Duration, n int) {
	atomic.AddInt64(&writeNanos, int64(d))
	atomic.AddInt64(&bytesOut, int64(n))
	if d >= StallThreshold {
		atomic.AddInt64(&stallNanos, int64(d))
	}
}

// ProxyStatus is the congestion snapshot served on /queueInfo.
type ProxyStatus struct {
	ActiveConnections int64   `json:"active_connections"` // Current forwarded requests in flight
	ProcessMem        int64   `json:"process_mem"`        // Proxy process RSS (bytes, diagnostic only)
	StallRatio        float64 `json:"stall_ratio"`        // Blocked-write time / transfer time over the window [0,1]
	ThroughputBps     float64 `json:"throughput_bps"`     // Bytes written per second over the window
}

// Window baseline: CheckQueue reports deltas since the previous call.
var window struct {
	sync.Mutex
	at             time.Time
	activeIntegral int64
	stallNanos     int64
	bytesOut       int64
}

// snapshot is the latest aggregated ProxyStatus. Only the aggregator writes it;
// the HTTP layer only reads it, so the number of /queueInfo callers cannot
// influence the window.
var snapshot atomic.Value // ProxyStatus

// StartAggregator samples the window every interval and publishes the result.
// The window baseline advances here and nowhere else: a monitoring script, an
// operator with curl or a port scanner hitting /queueInfo used to advance it
// too, which split the window StallRatio is computed over. A split window is
// short enough to contain no transfer at all, and such a window reports
// StallRatio 0 — indistinguishable from "downstream is fine" — while that
// ratio is the input of the control-plane scaling FSM.
func StartAggregator(ctx context.Context, interval time.Duration, logger *slog.Logger) {
	if interval <= 0 {
		interval = AggregateInterval
	}
	// Publish once immediately so the first poll is not answered with a 503.
	publish("init", logger)

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			publish("agg", logger)
		}
	}
}

// publish aggregates one window and stores it for the readers.
func publish(pre string, logger *slog.Logger) {
	snapshot.Store(CheckQueue(pre, logger))
}

// Latest returns the most recent snapshot, false before the first one exists.
func Latest() (ProxyStatus, bool) {
	s, ok := snapshot.Load().(ProxyStatus)
	return s, ok
}

// CheckQueue computes the congestion snapshot for the window since the last
// call and advances the baseline. StallRatio is the concurrency-weighted
// fraction of transfer time spent blocked on peer writes: downstream slow ->
// writes block -> ratio rises, regardless of process baseline memory or GC
// noise. Only the aggregator calls it; an HTTP caller must read Latest instead.
func CheckQueue(pre string, logger *slog.Logger) ProxyStatus {
	now := time.Now()

	mu.Lock()
	flushActiveLocked(now.UnixNano())
	activeNow := active
	integral := activeIntegral
	mu.Unlock()

	stall := atomic.LoadInt64(&stallNanos)
	bytes := atomic.LoadInt64(&bytesOut)

	s := ProxyStatus{ActiveConnections: activeNow}
	if p, err := process.NewProcess(int32(os.Getpid())); err == nil {
		if mem, err := p.MemoryInfo(); err == nil && mem != nil {
			s.ProcessMem = int64(mem.RSS)
		}
	}

	window.Lock()
	defer window.Unlock()
	if window.at.IsZero() {
		// First call: establish the baseline, no window to compare yet.
		window.at = now
		window.activeIntegral = integral
		window.stallNanos = stall
		window.bytesOut = bytes
		return s
	}

	dt := now.Sub(window.at)
	dTransfer := integral - window.activeIntegral
	dStall := stall - window.stallNanos
	dBytes := bytes - window.bytesOut
	window.at = now
	window.activeIntegral = integral
	window.stallNanos = stall
	window.bytesOut = bytes

	if dTransfer > 0 {
		s.StallRatio = float64(dStall) / float64(dTransfer)
	} else if dStall > 0 {
		// Stall time with no transfer time to divide by (a write finishing
		// right after its transfer ended, or a sub-tick window): the ratio is
		// undefined but the congestion is real, so clamp to 1 instead of
		// reporting the same 0 as an idle window.
		s.StallRatio = 1
	}
	if s.StallRatio > 1 {
		s.StallRatio = 1
	}
	if s.StallRatio < 0 {
		s.StallRatio = 0
	}
	if dt > 0 {
		s.ThroughputBps = float64(dBytes) / dt.Seconds()
	}

	if s.StallRatio > WarningLevelStall {
		logger.Warn("Congestion: peer writes blocked",
			slog.String("pre", pre), slog.Float64("stall_ratio", s.StallRatio),
			slog.Float64("warning_level", WarningLevelStall))
	}

	logger.Info("Proxy status", slog.String("pre", pre), slog.Any("ProxyStatus", s))
	return s
}

// GetQueueInfo serves GET /queueInfo from the latest snapshot. It never
// advances the window baseline, and it no longer pays for a process memory
// lookup per request: both now belong to the background aggregator.
func GetQueueInfo(logger *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		s, ok := Latest()
		if !ok {
			logger.Warn("queueInfo requested before the first aggregate")
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "no congestion sample yet"})
			return
		}
		c.JSON(http.StatusOK, s)
	}
}
