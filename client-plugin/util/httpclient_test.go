package util

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

// newTestServer starts a server and, when stall is true, keeps every response
// open until the test is done so a deliberately stalled handler does not end
// the response and does not block srv.Close (cleanups run LIFO).
func newTestServer(t *testing.T, stall bool, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	release := make(chan struct{})
	wrapped := handler
	if stall {
		wrapped = func(w http.ResponseWriter, r *http.Request) {
			handler(w, r)
			<-release
		}
	}
	srv := httptest.NewServer(wrapped)
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })
	return srv
}

func TestStreamingClientHasNoTotalTimeout(t *testing.T) {
	client := NewStreamingHTTPClient()
	if client.Timeout != 0 {
		t.Fatalf("client.Timeout = %v, want 0: a total timeout also bounds the body "+
			"and would abort a healthy multi-gigabyte chunk", client.Timeout)
	}
	tr, ok := client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport type = %T, want *http.Transport", client.Transport)
	}
	if tr.ResponseHeaderTimeout != StreamResponseHeaderTimeout {
		t.Errorf("ResponseHeaderTimeout = %v, want %v", tr.ResponseHeaderTimeout, StreamResponseHeaderTimeout)
	}
	if tr.TLSHandshakeTimeout != StreamTLSHandshakeTimeout {
		t.Errorf("TLSHandshakeTimeout = %v, want %v", tr.TLSHandshakeTimeout, StreamTLSHandshakeTimeout)
	}
	if tr.IdleConnTimeout != StreamIdleConnTimeout {
		t.Errorf("IdleConnTimeout = %v, want %v", tr.IdleConnTimeout, StreamIdleConnTimeout)
	}
}

func TestLongRunningClientAppliesWaitToBothBudgets(t *testing.T) {
	const wait = 7 * time.Second
	client := NewLongRunningHTTPClient(wait)
	if client.Timeout != 0 {
		t.Fatalf("client.Timeout = %v, want 0", client.Timeout)
	}
	tr, ok := client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport type = %T, want *http.Transport", client.Transport)
	}
	// A server-side copy or merge only answers when the work is done, so the
	// header wait must cover it; the old 10s header timeout killed it.
	if tr.ResponseHeaderTimeout != wait {
		t.Errorf("ResponseHeaderTimeout = %v, want %v", tr.ResponseHeaderTimeout, wait)
	}
}

// A body that is slower than the stall budget overall must still succeed: the
// budget is per socket operation, not per request.
func TestStreamingClientSurvivesBodySlowerThanIdleBudget(t *testing.T) {
	const idle = 500 * time.Millisecond
	const chunks = 8
	const gap = 100 * time.Millisecond // 8 gaps = 800ms > idle

	srv := newTestServer(t, false, func(w http.ResponseWriter, r *http.Request) {
		flusher, _ := w.(http.Flusher)
		for i := 0; i < chunks; i++ {
			if _, err := w.Write([]byte("chunk")); err != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
			time.Sleep(gap)
		}
	})

	client := &http.Client{Transport: newStreamingTransport(time.Second, idle)}
	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if want := chunks * len("chunk"); len(body) != want {
		t.Fatalf("body length = %d, want %d", len(body), want)
	}
}

// A peer that stops sending mid-body must fail fast instead of hanging until
// the caller's context expires.
func TestStreamingClientFailsOnStalledBody(t *testing.T) {
	const idle = 200 * time.Millisecond

	srv := newTestServer(t, true, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		if _, err := w.Write([]byte("partial")); err != nil {
			return
		}
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		// Stall forever: the handler is released only by the test cleanup.
	})

	client := &http.Client{Transport: newStreamingTransport(time.Second, idle)}
	start := time.Now()
	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	defer resp.Body.Close()

	_, err = io.ReadAll(resp.Body)
	if err == nil {
		t.Fatal("expected a stall error, got a complete body")
	}
	if !isTimeoutErr(err) {
		t.Fatalf("error = %v (%T), want a timeout", err, err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("stall detection took %v, want well under 5s", elapsed)
	}
}

// A server that accepts the connection but never answers must be rejected by
// the response header timeout.
func TestStreamingClientFailsWhenServerNeverAnswers(t *testing.T) {
	const headerTimeout = 200 * time.Millisecond

	srv := newTestServer(t, true, func(w http.ResponseWriter, r *http.Request) {})

	client := &http.Client{Transport: newStreamingTransport(headerTimeout, time.Second)}
	start := time.Now()
	if _, err := client.Get(srv.URL); err == nil {
		t.Fatal("expected an error from a server that never answers")
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("header timeout took %v, want well under 5s", elapsed)
	}
}

func TestStreamingTransportWithoutIdleBudgetLeavesConnUntouched(t *testing.T) {
	// idleTimeout <= 0 must not wrap the connection: no deadline is armed at
	// all, which is what the long-running client relies on when wait is 0.
	tr := newStreamingTransport(0, 0)
	if tr.ResponseHeaderTimeout != 0 {
		t.Fatalf("ResponseHeaderTimeout = %v, want 0 (no limit)", tr.ResponseHeaderTimeout)
	}
	srv := newTestServer(t, false, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})
	client := &http.Client{Transport: tr}
	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || string(body) != "ok" {
		t.Fatalf("body = %q, err = %v", body, err)
	}
}

func isTimeoutErr(err error) bool {
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}
