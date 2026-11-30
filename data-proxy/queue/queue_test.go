package queue

import (
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// The core signal: a transfer whose writes block must yield a high stall
// ratio WHILE STILL IN FLIGHT (no completion needed), and an idle window
// must yield zero.
func TestStallRatioWindow(t *testing.T) {
	logger := testLogger()
	CheckQueue("t", logger) // establish window baseline

	TransferStart()
	time.Sleep(100 * time.Millisecond)
	RecordWrite(80*time.Millisecond, 1024) // one blocked write

	s := CheckQueue("t", logger)
	if s.ActiveConnections != 1 {
		t.Fatalf("ActiveConnections = %d, want 1 (upload phase must count)", s.ActiveConnections)
	}
	// ~80ms blocked out of ~100ms in-flight; generous bounds for scheduling.
	if s.StallRatio <= 0.3 || s.StallRatio > 1 {
		t.Fatalf("StallRatio = %v, want in (0.3, 1] for a blocked in-flight transfer", s.StallRatio)
	}
	if s.ThroughputBps <= 0 {
		t.Fatalf("ThroughputBps = %v, want > 0 after 1024 bytes written", s.ThroughputBps)
	}
	TransferEnd()

	time.Sleep(20 * time.Millisecond)
	s = CheckQueue("t", logger)
	if s.ActiveConnections != 0 {
		t.Fatalf("ActiveConnections = %d, want 0 after TransferEnd", s.ActiveConnections)
	}
	if s.StallRatio != 0 {
		t.Fatalf("StallRatio = %v, want 0 for an idle window", s.StallRatio)
	}
}

// Writes faster than StallThreshold are healthy and must not count as stall.
func TestRecordWriteThreshold(t *testing.T) {
	before := atomic.LoadInt64(&stallNanos)
	RecordWrite(10*time.Millisecond, 100)
	if got := atomic.LoadInt64(&stallNanos); got != before {
		t.Fatalf("fast write counted as stall: delta = %v", got-before)
	}
	RecordWrite(100*time.Millisecond, 100)
	if got := atomic.LoadInt64(&stallNanos) - before; got < int64(100*time.Millisecond) {
		t.Fatalf("blocked write not fully counted: delta = %v", got)
	}
}

// Stall accumulated without matching transfer time (e.g. a write finishing
// right after its transfer ended) must clamp into [0,1], never exceed 1.
func TestStallRatioClamped(t *testing.T) {
	logger := testLogger()
	CheckQueue("t", logger) // baseline

	TransferStart()
	RecordWrite(2*time.Second, 1) // absurd stall vs ~µs of transfer time
	s := CheckQueue("t", logger)
	TransferEnd()

	if s.StallRatio != 1 {
		t.Fatalf("StallRatio = %v, want clamped to 1", s.StallRatio)
	}
}
