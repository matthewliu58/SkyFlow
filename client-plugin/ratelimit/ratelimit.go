package ratelimit

import (
	"context"
	"io"

	"golang.org/x/time/rate"
)

type RateLimitedReader struct {
	r       io.Reader
	limiter *rate.Limiter
	ctx     context.Context
}

func (rr *RateLimitedReader) Read(p []byte) (int, error) {
	if rr.limiter != nil {
		// WaitN rejects any n > burst outright. Cap the read size to the
		// burst so low rates (burst smaller than the caller's buffer, e.g.
		// io.Copy's 32KB) throttle in burst-sized steps instead of failing.
		if burst := rr.limiter.Burst(); burst > 0 && len(p) > burst {
			p = p[:burst]
		}
		// Rate limit by the number of bytes to be read this time
		if err := rr.limiter.WaitN(rr.ctx, len(p)); err != nil {
			return 0, err
		}
	}
	return rr.r.Read(p)
}

func NewRateLimitedReader(
	ctx context.Context,
	r io.Reader,
	limiter *rate.Limiter,
) *RateLimitedReader {
	if ctx == nil {
		ctx = context.Background()
	}

	return &RateLimitedReader{
		r:       r,
		limiter: limiter,
		ctx:     ctx,
	}
}
