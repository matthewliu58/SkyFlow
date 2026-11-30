package base

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"

	"client-plugin/util"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestExtractSourceDiskFromInterface(t *testing.T) {
	logger := testLogger()
	obj := map[string]interface{}{
		"ssh_user":       "alice",
		"ssh_host":       "10.0.0.1",
		"ssh_port":       "2222",
		"ssh_password":   "secret",
		"ssh_remote_dir": "/data",
	}
	srcDisk := ExtractSourceDiskFromInterface(obj, "t", logger)
	if srcDisk == nil {
		t.Fatal("expected non-nil SourceDisk")
	}
	if srcDisk.User != "alice" || srcDisk.Host != "10.0.0.1" || srcDisk.Port != "2222" ||
		srcDisk.Password != "secret" || srcDisk.RemoteDir != "/data" {
		t.Fatalf("unexpected fields: %+v", srcDisk)
	}

	if got := ExtractSourceDiskFromInterface(nil, "t", logger); got != nil {
		t.Fatalf("nil input should return nil, got %+v", got)
	}
}

func TestSSHAddr(t *testing.T) {
	cases := []struct {
		host, port, want string
	}{
		{"10.0.0.1", "2222", "10.0.0.1:2222"},
		{"10.0.0.1", "", "10.0.0.1:22"}, // default SSH port
		{"::1", "22", "[::1]:22"},       // IPv6 gets brackets
	}
	for _, c := range cases {
		srcDisk := &SourceDisk{Host: c.host, Port: c.port}
		if got := srcDisk.SSHAddr(); got != c.want {
			t.Errorf("SSHAddr(host=%q, port=%q) = %q, want %q", c.host, c.port, got, c.want)
		}
	}
}

// Regression: InitInterface must pass host:port (not bare host) to the
// remote SSH adapters, otherwise ssh.Dial fails with "missing port".
// Port 1 on localhost is closed, so the dial error must mention 127.0.0.1:1.
func TestInitInterfaceRemoteDiskPassesSSHPort(t *testing.T) {
	logger := testLogger()
	us := UploadStruct{
		Proxy: Proxy{LocalDir: t.TempDir()},
		Source: StorageEndpoint{Type: util.RemoteDisk, Params: map[string]interface{}{
			"ssh_user":       "alice",
			"ssh_host":       "127.0.0.1",
			"ssh_port":       "1",
			"ssh_password":   "secret",
			"ssh_remote_dir": "/data",
		}},
	}
	fileOps := InitInterface(false, us, "t", logger)
	if fileOps.GetFileSize == nil || fileOps.DownloadFile == nil {
		t.Fatal("remote interfaces not initialized")
	}
	_, err := fileOps.GetFileSize.GetFileSize(context.Background(), "f.bin", "t", logger)
	if err == nil || !strings.Contains(err.Error(), "127.0.0.1:1") {
		t.Fatalf("expected dial to 127.0.0.1:1, got: %v", err)
	}
}
