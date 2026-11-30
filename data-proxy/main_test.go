package main

import (
	"bytes"
	"data-proxy/queue"
	"io"
	"log/slog"
	"net"
	"testing"
	"time"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// A Write on an outbound connection that blocks (peer not draining) must be
// captured as stall: net.Pipe is unbuffered, so Write blocks until the peer
// reads — sleeping before the read guarantees a measurable block.
func TestTimingConnRecordsBackpressure(t *testing.T) {
	logger := testLogger()
	queue.CheckQueue("t", logger) // window baseline

	queue.TransferStart()
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	tc := &timingConn{Conn: c1}

	done := make(chan struct{})
	go func() {
		_, _ = tc.Write(make([]byte, 4096))
		close(done)
	}()

	time.Sleep(80 * time.Millisecond) // let Write block past StallThreshold
	_, _ = io.ReadFull(c2, make([]byte, 4096))
	<-done
	queue.TransferEnd()

	s := queue.CheckQueue("t", logger)
	if s.StallRatio <= 0.5 {
		t.Fatalf("StallRatio = %v, want > 0.5 for a blocked outbound write", s.StallRatio)
	}
}

// The response-path writer must capture backpressure toward the previous
// hop / client the same way (download direction).
func TestStallWriterRecordsBackpressure(t *testing.T) {
	logger := testLogger()
	queue.CheckQueue("t", logger) // window baseline

	queue.TransferStart()
	sw := &stallWriter{w: slowWriter{}}
	_, _ = io.Copy(sw, bytes.NewReader([]byte("x")))
	queue.TransferEnd()

	s := queue.CheckQueue("t", logger)
	if s.StallRatio <= 0.5 {
		t.Fatalf("StallRatio = %v, want > 0.5 for a blocked response write", s.StallRatio)
	}
}

type slowWriter struct{}

func (slowWriter) Write(p []byte) (int, error) {
	time.Sleep(60 * time.Millisecond)
	return len(p), nil
}
