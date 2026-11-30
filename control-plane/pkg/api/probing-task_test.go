package api

import (
	"os"
	"path/filepath"
	"testing"
)

// chdirTemp creates a temp dir with the given files and chdirs into it for
// the duration of the test (restored via cleanup).
func chdirTemp(t *testing.T, files map[string]string) {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })
}

// Regression: `go run` puts the binary in a temp build dir without
// probe-targets.json; loading must fall back to the working directory
// instead of failing (which used to exit the whole process).
func TestLoadCloudStorageTargetsCwdFallback(t *testing.T) {
	chdirTemp(t, map[string]string{
		probeTargets: `[{"provider":"gcp","ip":"5.6.7.8","port":443,"region":"asia","id":"sg"}]`,
	})

	m, err := LoadCloudStorageTargets()
	if err != nil {
		t.Fatalf("LoadCloudStorageTargets failed: %v", err)
	}
	if len(m) != 1 {
		t.Fatalf("len = %d, want 1", len(m))
	}
	if m["5.6.7.8"].Port != 443 || m["5.6.7.8"].ID != "sg" {
		t.Fatalf("target = %+v, want port 443 id sg", m["5.6.7.8"])
	}
}

func TestLoadCloudStorageTargetsMissing(t *testing.T) {
	chdirTemp(t, nil)
	if _, err := LoadCloudStorageTargets(); err == nil {
		t.Fatal("expected error when probe-targets.json is absent everywhere")
	}
}

func TestLoadCloudStorageTargetsBadJSON(t *testing.T) {
	chdirTemp(t, map[string]string{probeTargets: `{not json`})
	if _, err := LoadCloudStorageTargets(); err == nil {
		t.Fatal("expected unmarshal error for invalid JSON")
	}
}
