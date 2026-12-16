package util

import (
	"context"
	"net"
	"net/http"
	"time"
)

// StreamStallTimeout bounds how long a single socket read or write may block
// before the transfer counts as stalled. A total http.Client.Timeout cannot be
// used on the data path: it bounds the whole request including the body, so a
// healthy 512 MiB chunk (about 43 s at 100 Mbps) would be aborted mid-transfer.
// A per-operation deadline instead fails a peer that stopped moving data while
// leaving a slow-but-alive transfer alone for as long as it keeps progressing.
const StreamStallTimeout = 60 * time.Second

const (
	dialTimeout        = 15 * time.Second
	keepAliveInterval  = 30 * time.Second
	tlsHandshakeBudget = 10 * time.Second
	headerWaitBudget   = 10 * time.Second
)

// stallTimeoutConn re-arms a deadline before every read and write, so each
// operation gets a fresh budget. Progress resets the clock; silence does not.
type stallTimeoutConn struct {
	net.Conn
	stall time.Duration
}

func (c *stallTimeoutConn) Read(b []byte) (int, error) {
	if err := c.Conn.SetReadDeadline(time.Now().Add(c.stall)); err != nil {
		return 0, err
	}
	return c.Conn.Read(b)
}

func (c *stallTimeoutConn) Write(b []byte) (int, error) {
	if err := c.Conn.SetWriteDeadline(time.Now().Add(c.stall)); err != nil {
		return 0, err
	}
	return c.Conn.Write(b)
}

// newStallTransport builds a transport whose connections carry a per-operation
// stall budget. headerWait bounds the wait for response headers, which is the
// only phase a long-running server-side call actually spends its time in.
func newStallTransport(stall, headerWait time.Duration) *http.Transport {
	return &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			conn, err := (&net.Dialer{
				Timeout:   dialTimeout,
				KeepAlive: keepAliveInterval,
			}).DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			return &stallTimeoutConn{Conn: conn, stall: stall}, nil
		},
		TLSHandshakeTimeout:   tlsHandshakeBudget,
		ResponseHeaderTimeout: headerWait,
	}
}

// NewStreamingHTTPClient returns a client for long-lived body transfers.
// http.Client.Timeout stays zero on purpose: the body is bounded by the
// caller's context plus the per-operation stall budget, never by a total that
// would cut a working transfer.
func NewStreamingHTTPClient(stall time.Duration) *http.Client {
	return &http.Client{Transport: newStallTransport(stall, headerWaitBudget)}
}

// NewLongRunningHTTPClient returns a client for calls where the server only
// answers once the work is done (server-side copy, chunk merge). The response
// header arrives last, so both the header wait and the stall budget are `wait`.
func NewLongRunningHTTPClient(wait time.Duration) *http.Client {
	return &http.Client{Transport: newStallTransport(wait, wait)}
}
