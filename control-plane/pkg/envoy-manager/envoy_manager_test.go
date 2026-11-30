package envoy_manager

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func emLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func testGlobalCfg() *EnvoyGlobalConfig {
	return &EnvoyGlobalConfig{
		AdminPort:   9901,
		PathBase:    "/tmp",
		Ports:       []EnvoyPortConfig{{Port: 8090, Enabled: true}},
		TargetAddrs: []EnvoyTargetAddr{{IP: "1.2.3.4", Port: 8095}},
	}
}

// Regression: deleting the last target used to render an empty lb_endpoints
// list, which Envoy rejects -> every scale-to-zero reload failed.
func TestRenderEnvoyYamlConfigZeroTargets(t *testing.T) {
	cfg := testGlobalCfg()
	cfg.TargetAddrs = nil
	path := filepath.Join(t.TempDir(), "envoy.yaml")

	if err := RenderEnvoyYamlConfig(cfg, path); err != nil {
		t.Fatalf("render zero targets: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s := string(data)
	if !strings.Contains(s, "listeners: []") || !strings.Contains(s, "clusters: []") {
		t.Fatalf("zero-target config must render explicit empty lists:\n%s", s)
	}
	if strings.Contains(s, "target_cluster") {
		t.Fatal("zero-target config must not reference a cluster with no endpoints")
	}
}

func TestRenderEnvoyYamlConfigWithTargets(t *testing.T) {
	cfg := testGlobalCfg()
	cfg.TargetAddrs = append(cfg.TargetAddrs, EnvoyTargetAddr{IP: "5.6.7.8", Port: 8095})
	path := filepath.Join(t.TempDir(), "envoy.yaml")

	if err := RenderEnvoyYamlConfig(cfg, path); err != nil {
		t.Fatalf("render: %v", err)
	}
	data, _ := os.ReadFile(path)
	s := string(data)
	for _, want := range []string{"address: 1.2.3.4", "address: 5.6.7.8", "port_value: 8095", "target_cluster", "/health"} {
		if !strings.Contains(s, want) {
			t.Fatalf("rendered config missing %q", want)
		}
	}
}

func TestApplyTargetAction(t *testing.T) {
	base := []EnvoyTargetAddr{{IP: "1.1.1.1", Port: 8095}, {IP: "2.2.2.2", Port: 8095}}

	tests := []struct {
		name    string
		current []EnvoyTargetAddr
		targets []EnvoyTargetAddr
		action  string
		want    []EnvoyTargetAddr
	}{
		{"add new", base, []EnvoyTargetAddr{{IP: "3.3.3.3", Port: 8095}}, "add",
			[]EnvoyTargetAddr{{IP: "1.1.1.1", Port: 8095}, {IP: "2.2.2.2", Port: 8095}, {IP: "3.3.3.3", Port: 8095}}},
		{"add duplicate is idempotent", base, []EnvoyTargetAddr{{IP: "1.1.1.1", Port: 8095}}, "add", base},
		{"del one keeps order", base, []EnvoyTargetAddr{{IP: "1.1.1.1", Port: 8095}}, "del",
			[]EnvoyTargetAddr{{IP: "2.2.2.2", Port: 8095}}},
		{"del all yields empty", base, base, "del", []EnvoyTargetAddr{}},
		{"unknown action unchanged", base, []EnvoyTargetAddr{{IP: "9.9.9.9", Port: 8095}}, "bogus", base},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := applyTargetAction(tc.current, tc.targets, tc.action)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

// Regression: a failed hot reload used to leave GlobalCfg and the on-disk
// config ahead of the running Envoy. Both must roll back.
func TestUpdateGlobalTargetAddrsRollbackOnReloadFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "envoy.yaml")
	o := NewEnvoyOperator("127.0.0.1:9901", path)
	o.GlobalCfg = testGlobalCfg()
	if o.IsEnvoyRunning() {
		t.Skip("a real envoy is running on this host; cannot force reload failure")
	}
	orig := append([]EnvoyTargetAddr(nil), o.GlobalCfg.TargetAddrs...)

	err := o.UpdateGlobalTargetAddrs([]EnvoyTargetAddr{{IP: "9.9.9.9", Port: 8095}}, "add", "t", emLogger(), emLogger())
	if err == nil {
		t.Fatal("reload must fail with no envoy running")
	}
	if !reflect.DeepEqual(o.GlobalCfg.TargetAddrs, orig) {
		t.Fatalf("GlobalCfg = %v, want rolled back to %v", o.GlobalCfg.TargetAddrs, orig)
	}
	data, _ := os.ReadFile(path)
	if strings.Contains(string(data), "9.9.9.9") || !strings.Contains(string(data), "1.2.3.4") {
		t.Fatal("on-disk config must be re-rendered to the rolled-back state")
	}
}
