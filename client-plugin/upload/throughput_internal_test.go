package upload

import (
	"testing"
	"time"
)

// throughputMbps is pure observability math, but a wrong scale factor would
// silently mis-report every throttled run, so the conversion is pinned down.
func TestThroughputMbps(t *testing.T) {
	cases := []struct {
		name  string
		bytes int64
		dur   time.Duration
		want  float64
	}{
		{name: "one MiB in one second is 8 Mbps", bytes: 1024 * 1024, dur: time.Second, want: 8},
		{name: "same bytes over two seconds halves it", bytes: 1024 * 1024, dur: 2 * time.Second, want: 4},
		{name: "zero bytes", bytes: 0, dur: time.Second, want: 0},
		{name: "zero duration", bytes: 1024, dur: 0, want: 0},
		{name: "negative bytes", bytes: -1, dur: time.Second, want: 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := throughputMbps(tc.bytes, tc.dur); got != tc.want {
				t.Fatalf("throughputMbps(%d, %v) = %v, want %v", tc.bytes, tc.dur, got, tc.want)
			}
		})
	}
}
