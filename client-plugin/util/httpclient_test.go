package util

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

// A stalled body must fail inside the stall budget, otherwise the in-flight
// chunk would hang until the file-level context expires.
func TestStreamingClientFailsStalledBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "64")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(make([]byte, 8))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		time.Sleep(2 * time.Second) // silence far longer than the budget
	}))
	defer srv.Close()

	client := NewStreamingHTTPClient(200 * time.Millisecond)
	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	defer resp.Body.Close()

	if _, err = io.ReadAll(resp.Body); err == nil {
		t.Fatal("expected a stall error, got nil")
	}
	var ne net.Error
	if !errors.As(err, &ne) || !ne.Timeout() {
		t.Fatalf("want a timeout error, got %v", err)
	}
}

// The budget is per socket operation, not per request: a transfer that keeps
// making progress must survive even when its total duration exceeds the stall
// budget several times over.
func TestStreamingClientKeepsSlowTransferAlive(t *testing.T) {
	const (
		pieces = 20
		gap    = 50 * time.Millisecond
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(pieces*8))
		w.WriteHeader(http.StatusOK)
		f, _ := w.(http.Flusher)
		for i := 0; i < pieces; i++ {
			_, _ = w.Write(make([]byte, 8))
			if f != nil {
				f.Flush()
			}
			time.Sleep(gap)
		}
	}))
	defer srv.Close()

	client := NewStreamingHTTPClient(300 * time.Millisecond) // budget > gap, < total
	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("a progressing transfer was cut off: %v", err)
	}
	if len(body) != pieces*8 {
		t.Fatalf("body length = %d, want %d", len(body), pieces*8)
	}
}

// A total timeout would abort a healthy multi-gigabyte chunk, so it must stay
// zero on both data-path clients.
func TestDataPathClientsHaveNoTotalTimeout(t *testing.T) {
	if c := NewStreamingHTTPClient(StreamStallTimeout); c.Timeout != 0 {
		t.Fatalf("streaming client Timeout = %v, want 0", c.Timeout)
	}
	if c := NewLongRunningHTTPClient(time.Minute); c.Timeout != 0 {
		t.Fatalf("long-running client Timeout = %v, want 0", c.Timeout)
	}
}

// A server-side call answers only when the work is done, so its budget belongs
// to the response-header wait.
func TestLongRunningClientWaitsForResponseHeader(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond) // the server works before answering
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("done"))
	}))
	defer srv.Close()

	resp, err := NewLongRunningHTTPClient(2 * time.Second).Get(srv.URL)
	if err != nil {
		t.Fatalf("header arriving inside the budget must succeed: %v", err)
	}
	defer resp.Body.Close()
	if body, _ := io.ReadAll(resp.Body); string(body) != "done" {
		t.Fatalf("body = %q, want %q", body, "done")
	}

	if _, err = NewLongRunningHTTPClient(50 * time.Millisecond).Get(srv.URL); err == nil {
		t.Fatal("expected a header timeout when the server outlasts the budget")
	}
}
