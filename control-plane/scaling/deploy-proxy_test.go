package scaling

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"control-plane/util"

	"gopkg.in/yaml.v3"
)

func withNodeConfig(t *testing.T, publicIP string) {
	t.Helper()
	old := util.Config_
	util.Config_ = &util.Config{Node: util.NodeConfig{IP: util.NodeIP{Public: publicIP}}}
	t.Cleanup(func() { util.Config_ = old })
}

func TestRenderPlaneConfig(t *testing.T) {
	withNodeConfig(t, "1.2.3.4")
	dir := t.TempDir()
	staged := "envoy_path: /root/envoy\ncontrol_host: \"http://127.0.0.1:8081\"\n"
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(staged), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := renderPlaneConfig(dir, "t", fsmLogger()); err != nil {
		t.Fatalf("renderPlaneConfig: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(dir, "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]interface{}
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg["control_host"] != "http://1.2.3.4:8081" {
		t.Fatalf("control_host = %v, want rendered node address", cfg["control_host"])
	}
	if cfg["envoy_path"] != "/root/envoy" {
		t.Fatalf("envoy_path = %v, want preserved", cfg["envoy_path"])
	}
}

func TestRenderPlaneConfigMissingFile(t *testing.T) {
	withNodeConfig(t, "1.2.3.4")
	if err := renderPlaneConfig(t.TempDir(), "t", fsmLogger()); err == nil {
		t.Fatal("missing staged config must fail the deploy, not pass silently")
	}
}

func TestRenderPlaneConfigBadYAML(t *testing.T) {
	withNodeConfig(t, "1.2.3.4")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(":::bad"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := renderPlaneConfig(dir, "t", fsmLogger()); err == nil {
		t.Fatal("bad yaml must error")
	}
}

func TestWaitHealthReady(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// First two probes fail, then the service "comes up".
		if atomic.AddInt32(&calls, 1) <= 2 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	if err := waitHealthReady(srv.URL, 4, time.Millisecond, "t", fsmLogger()); err != nil {
		t.Fatalf("waitHealthReady: %v", err)
	}
	if atomic.LoadInt32(&calls) != 3 {
		t.Fatalf("calls = %d, want 3 (two retries then success)", calls)
	}
}

func TestWaitHealthReadyNeverUp(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	err := waitHealthReady(srv.URL, 3, time.Millisecond, "t", fsmLogger())
	if err == nil || !strings.Contains(err.Error(), "after 3 attempts") {
		t.Fatalf("err = %v, want failure after exhausting attempts", err)
	}
}

func TestBuildDeployCommands(t *testing.T) {
	check := buildCheckCmd("/root/data-proxy", "data-proxy")
	if !strings.Contains(check, `test -x "data-proxy"`) {
		t.Fatalf("check cmd missing explicit executable test: %s", check)
	}

	start := buildStartCmd("/root/data-proxy", "data-proxy")
	if !strings.Contains(start, "nohup ./\"data-proxy\"") || !strings.Contains(start, "nohup.out") {
		t.Fatalf("start cmd malformed: %s", start)
	}

	opt := buildOptimizeCmd("/root/data-proxy")
	if !strings.Contains(opt, "trans-optimization.sh") || !strings.Contains(opt, "trans_optimization.sh") {
		t.Fatalf("optimize cmd must accept both script names: %s", opt)
	}
}

func TestDialSSHWithRetryFails(t *testing.T) {
	// Grab a port that is guaranteed closed.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()

	cfg := &SSHConfig{Username: "root", Host: "127.0.0.1", Port: fmt.Sprint(port), Password: "x"}
	_, err = dialSSHWithRetry(cfg, 2, time.Millisecond, "t", fsmLogger())
	if err == nil || !strings.Contains(err.Error(), "after 2 attempts") {
		t.Fatalf("err = %v, want bounded retry failure", err)
	}
}
