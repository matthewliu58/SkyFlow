package config

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeTransport struct {
	body string
	err  error
}

func (f *fakeTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if f.err != nil {
		return nil, f.err
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(f.body)),
		Header:     make(http.Header),
	}, nil
}

// stubPublicIP replaces http.DefaultClient so GetPublicIP never hits the network.
func stubPublicIP(t *testing.T, body string, err error) {
	t.Helper()
	old := http.DefaultClient
	http.DefaultClient = &http.Client{Transport: &fakeTransport{body: body, err: err}}
	t.Cleanup(func() { http.DefaultClient = old })
}

// configPathNextToExe returns the config.yaml path ReadYamlConfig looks for.
func configPathNextToExe(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(filepath.Dir(exe), "config.yaml")
}

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestReadYamlConfigSuccess(t *testing.T) {
	stubPublicIP(t, "1.2.3.4\n", nil)
	path := configPathNextToExe(t)
	// Regression: the yaml key must match the shipped config.yaml spelling
	// (gcp_service_account); a mismatched tag silently loads an empty path.
	yaml := "port: \"9090\"\ncontrol_host: \"http://cp:8080\"\nlocal_base_dir: \"/tmp/base\"\ngcp_service_account: \"/tmp/sa.json\"\n"
	if err := os.WriteFile(path, []byte(yaml), 0644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(path) })

	cfg, err := ReadYamlConfig(testLogger())
	if err != nil {
		t.Fatalf("ReadYamlConfig: %v", err)
	}
	if cfg.Port != "9090" || cfg.ControlHost != "http://cp:8080" ||
		cfg.LocalBaseDir != "/tmp/base" || cfg.GCPServiceAccount != "/tmp/sa.json" {
		t.Fatalf("cfg = %+v", cfg)
	}
	if PublicIp != "1.2.3.4" {
		t.Fatalf("PublicIp = %q, want 1.2.3.4", PublicIp)
	}
}

func TestReadYamlConfigMissingFile(t *testing.T) {
	path := configPathNextToExe(t)
	_ = os.Remove(path)
	if _, err := ReadYamlConfig(testLogger()); err == nil ||
		!strings.Contains(err.Error(), "config file not found") {
		t.Fatalf("expected not-found error, got %v", err)
	}
}

func TestReadYamlConfigInvalidYaml(t *testing.T) {
	path := configPathNextToExe(t)
	if err := os.WriteFile(path, []byte("port: [unclosed"), 0644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(path) })
	if _, err := ReadYamlConfig(testLogger()); err == nil ||
		!strings.Contains(err.Error(), "failed to parse yaml") {
		t.Fatalf("expected parse error, got %v", err)
	}
}

func TestReadYamlConfigPublicIPFailure(t *testing.T) {
	// Public IP lookup failure must only warn, config still loads.
	stubPublicIP(t, "", errors.New("no network"))
	path := configPathNextToExe(t)
	if err := os.WriteFile(path, []byte("port: \"1\"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(path) })

	cfg, err := ReadYamlConfig(testLogger())
	if err != nil || cfg.Port != "1" {
		t.Fatalf("cfg=%+v err=%v, want loaded config despite IP failure", cfg, err)
	}
}
