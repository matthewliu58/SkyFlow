package ratelimit

import (
	"bytes"
	"context"
	"io"
	"testing"
	"time"

	"golang.org/x/time/rate"
)

func TestNilLimiterPassthrough(t *testing.T) {
	data := bytes.Repeat([]byte("ab"), 1024)
	rr := NewRateLimitedReader(context.Background(), bytes.NewReader(data), nil)

	got, err := io.ReadAll(rr)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !bytes.Equal(got, data) {
		t.Fatal("content mismatch with nil limiter")
	}
}

func TestNilContextDefaultsToBackground(t *testing.T) {
	rr := NewRateLimitedReader(nil, bytes.NewReader([]byte("x")), nil)
	got, err := io.ReadAll(rr)
	if err != nil || string(got) != "x" {
		t.Fatalf("got %q, err %v", got, err)
	}
}

func TestRateLimitingSlowsReads(t *testing.T) {
	// 4KB/s with 4KB burst: first 4KB instant, next 4KB takes ~1s
	data := bytes.Repeat([]byte("x"), 8192)
	limiter := rate.NewLimiter(4096, 4096)
	rr := NewRateLimitedReader(context.Background(), bytes.NewReader(data), limiter)

	start := time.Now()
	got, err := io.ReadAll(rr) // io.ReadAll uses 512B buffers, well under burst
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	elapsed := time.Since(start)

	if !bytes.Equal(got, data) {
		t.Fatal("content mismatch under rate limiting")
	}
	if elapsed < 800*time.Millisecond {
		t.Fatalf("8KB at 4KB/s finished in %v, limiter not applied", elapsed)
	}
}

// Regression: a read larger than the burst used to fail WaitN outright,
// breaking low-rate limits with io.Copy's 32KB buffer. Reads must now be
// capped to the burst and throttled in burst-sized steps instead.
func TestReadLargerThanBurstThrottles(t *testing.T) {
	limiter := rate.NewLimiter(1<<20, 4) // fast rate, tiny 4-byte burst
	rr := NewRateLimitedReader(context.Background(), bytes.NewReader(make([]byte, 16)), limiter)

	n, err := rr.Read(make([]byte, 8))
	if err != nil {
		t.Fatalf("read larger than burst must throttle, not fail: %v", err)
	}
	if n > 4 {
		t.Fatalf("read %d bytes, want capped to burst 4", n)
	}

	got, err := io.ReadAll(rr)
	if err != nil || len(got) != 16-n {
		t.Fatalf("remaining read = %d bytes, err %v; want %d", len(got), err, 16-n)
	}
}

func TestCanceledContextStopsRead(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	limiter := rate.NewLimiter(1, 1) // 1 byte/s, burst 1
	rr := NewRateLimitedReader(ctx, bytes.NewReader(make([]byte, 64)), limiter)

	// first read consumes the burst token
	if _, err := rr.Read(make([]byte, 1)); err != nil {
		t.Fatalf("first read: %v", err)
	}
	cancel()
	// second read needs to wait ~1s, but ctx is canceled
	start := time.Now()
	_, err := rr.Read(make([]byte, 1))
	if err == nil {
		t.Fatal("expected context error after cancel")
	}
	if time.Since(start) > 500*time.Millisecond {
		t.Fatal("canceled read blocked too long")
	}
}
