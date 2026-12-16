package util

import (
	"context"
	"net"
	"net/http"
	"time"
)

// Timeouts shared by every HTTP client on the data path.
const (
	// StreamDialTimeout bounds the TCP connect.
	StreamDialTimeout = 15 * time.Second
	// StreamKeepAlive is the TCP keep-alive probe interval.
	StreamKeepAlive = 30 * time.Second
	// StreamTLSHandshakeTimeout bounds the TLS handshake.
	StreamTLSHandshakeTimeout = 10 * time.Second
	// StreamResponseHeaderTimeout bounds the wait for the response status line
	// and headers. It never covers the body: a backend that accepts the
	// request but never answers must fail fast, while a slow multi-gigabyte
	// body must not.
	StreamResponseHeaderTimeout = 30 * time.Second
	// StreamIdleTimeout is the per-socket-operation stall budget: every read
	// and every write must make progress within this window.
	StreamIdleTimeout = 60 * time.Second
	// StreamIdleConnTimeout is how long an idle keep-alive connection is kept.
	StreamIdleConnTimeout = 90 * time.Second
)

// NewStreamingHTTPClient returns a client for requests that carry or receive a
// large body (chunk download, chunk upload, client-side merge).
//
// http.Client.Timeout is deliberately left at zero. It bounds the whole
// request including the body, so a healthy 2 GiB chunk would be aborted by any
// "reasonable" total timeout: 2 GiB needs ~170s at 100 Mbps and ~17s at
// 1 Gbps, which is far beyond the 30s/1min values this code used to carry.
// Liveness is enforced per socket operation instead (StreamIdleTimeout), and
// the caller's context still bounds the transfer as a whole.
func NewStreamingHTTPClient() *http.Client {
	return &http.Client{
		Transport: newStreamingTransport(StreamResponseHeaderTimeout, StreamIdleTimeout),
	}
}

// NewLongRunningHTTPClient returns a client for requests that block on
// server-side work and only answer once it is done (UploadPartCopy,
// CompleteMultipartUpload, chunk merge). Their response headers arrive with
// the result, so both the header timeout and the stall budget must cover the
// server-side work. Pass 0 to disable both.
func NewLongRunningHTTPClient(wait time.Duration) *http.Client {
	return &http.Client{
		Transport: newStreamingTransport(wait, wait),
	}
}

// newStreamingTransport builds a transport whose only deadlines are
// connection setup, the response header wait and a per-operation stall
// budget. A zero responseHeaderTimeout or idleTimeout means "no limit".
func newStreamingTransport(responseHeaderTimeout, idleTimeout time.Duration) *http.Transport {
	dialer := &net.Dialer{
		Timeout:   StreamDialTimeout,
		KeepAlive: StreamKeepAlive,
	}
	return &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			conn, err := dialer.DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			if idleTimeout <= 0 {
				return conn, nil
			}
			return &stallTimeoutConn{Conn: conn, idle: idleTimeout}, nil
		},
		TLSHandshakeTimeout:   StreamTLSHandshakeTimeout,
		ResponseHeaderTimeout: responseHeaderTimeout,
		IdleConnTimeout:       StreamIdleConnTimeout,
		ExpectContinueTimeout: 1 * time.Second,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   16,
	}
}

// stallTimeoutConn re-arms a read/write deadline before every operation, so a
// peer that silently stops sending data fails after idle instead of hanging
// forever now that the client has no total timeout. Because the deadline is
// per operation rather than per request, a slow but healthy multi-hour
// transfer survives while a dead connection does not.
type stallTimeoutConn struct {
	net.Conn
	idle time.Duration
}

func (c *stallTimeoutConn) Read(b []byte) (int, error) {
	if err := c.Conn.SetReadDeadline(time.Now().Add(c.idle)); err != nil {
		return 0, err
	}
	return c.Conn.Read(b)
}

func (c *stallTimeoutConn) Write(b []byte) (int, error) {
	if err := c.Conn.SetWriteDeadline(time.Now().Add(c.idle)); err != nil {
		return 0, err
	}
	return c.Conn.Write(b)
}
