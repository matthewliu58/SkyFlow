package probing

import (
	"io"
	"log/slog"
	"net"
	"testing"
	"time"
)

func probeLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// Regression: latestResults used to merge forever, so targets that vanished
// from the task list kept being reported as stale ghost links. Each round
// must replace the map, dropping absent targets.
func TestUpdateLatestResultsPrunesStaleTargets(t *testing.T) {
	updateLatestResults([]Result{{Target: ProbeTask{IP: "1.1.1.1"}}})
	updateLatestResults([]Result{{Target: ProbeTask{IP: "2.2.2.2"}}})

	got := GetLatestResults()
	if _, ok := got["1.1.1.1"]; ok {
		t.Fatal("stale target 1.1.1.1 still present after a round without it")
	}
	if _, ok := got["2.2.2.2"]; !ok || len(got) != 1 {
		t.Fatalf("results = %v, want only 2.2.2.2", got)
	}
}

func TestDoProbeLossRTTReachableTarget(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			conn.Close()
		}
	}()

	port := ln.Addr().(*net.TCPAddr).Port
	targets := []ProbeTask{{IP: "127.0.0.1", Port: port}}
	doProbeLossRTT(targets, Config{Concurrency: 1, Timeout: 2 * time.Second, Attempts: 3}, "t", probeLogger())

	r, ok := GetLatestResults()["127.0.0.1"]
	if !ok {
		t.Fatal("no result for probed target")
	}
	if r.Failures != 0 || r.LossRate != 0 {
		t.Fatalf("reachable target: failures=%d loss=%v, want 0/0", r.Failures, r.LossRate)
	}
	if r.Attempts != 3 {
		t.Fatalf("attempts = %d, want 3", r.Attempts)
	}
}

// Documents the probe semantics: a refused connection (RST, no service on the
// port) still proves reachability, so it counts as success, not loss. Only
// dial timeouts count as loss.
func TestDoProbeLossRTTRefusedCountsReachable(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close() // nothing listens on this port now -> connection refused

	targets := []ProbeTask{{IP: "127.0.0.1", Port: port}}
	doProbeLossRTT(targets, Config{Concurrency: 1, Timeout: 2 * time.Second, Attempts: 3}, "t", probeLogger())

	r := GetLatestResults()["127.0.0.1"]
	if r.LossRate != 0 {
		t.Fatalf("refused port loss = %v, want 0 (RST means reachable)", r.LossRate)
	}
}
