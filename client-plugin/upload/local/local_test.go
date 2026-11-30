package local

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func writeTemp(t *testing.T, dir, name string, data []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), data, 0644); err != nil {
		t.Fatal(err)
	}
}

func TestGetFileSize(t *testing.T) {
	dir := t.TempDir()
	logger := testLogger()
	writeTemp(t, dir, "f.bin", bytes.Repeat([]byte("a"), 1234))
	gs := NewGetSize(dir, "t", logger)

	size, err := gs.GetFileSize(context.Background(), "f.bin", "t", logger)
	if err != nil || size != 1234 {
		t.Fatalf("size=%d err=%v, want 1234/nil", size, err)
	}

	if _, err := gs.GetFileSize(context.Background(), "missing.bin", "t", logger); err == nil {
		t.Fatal("expected error for missing file")
	}

	if err := os.Mkdir(filepath.Join(dir, "sub"), 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := gs.GetFileSize(context.Background(), "sub", "t", logger); err == nil {
		t.Fatal("expected error for directory")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := gs.GetFileSize(ctx, "f.bin", "t", logger); err == nil {
		t.Fatal("expected error for canceled context")
	}
}

func TestDownloadFileFullRead(t *testing.T) {
	dir := t.TempDir()
	logger := testLogger()
	data := bytes.Repeat([]byte("abcdef"), 100)
	writeTemp(t, dir, "f.bin", data)
	d := NewDownload(dir, "t", logger)

	rc, err := d.DownloadFile(context.Background(), "f.bin", "", 0, 0, "", true, "t", logger)
	if err != nil {
		t.Fatalf("DownloadFile: %v", err)
	}
	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("got %d bytes, want %d", len(got), len(data))
	}
	if err := rc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// Double close is a no-op; read after close must fail.
	if err := rc.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if _, err := rc.Read(make([]byte, 1)); err == nil {
		t.Fatal("expected read-after-close error")
	}
}

func TestDownloadFileRange(t *testing.T) {
	dir := t.TempDir()
	logger := testLogger()
	data := []byte("0123456789")
	writeTemp(t, dir, "f.bin", data)
	d := NewDownload(dir, "t", logger)

	cases := []struct {
		name          string
		start, length int64
		want          string
		wantErr       bool
	}{
		{"middle range", 2, 3, "234", false},
		{"truncated to EOF", 8, 100, "89", false},
		{"single byte", 0, 1, "0", false},
		{"negative start", -1, 2, "", true},
		{"start beyond EOF", 10, 2, "", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rc, err := d.DownloadFile(context.Background(), "f.bin", "", c.start, c.length, "", true, "t", logger)
			if c.wantErr {
				if err == nil {
					t.Fatal("expected error")
				}
				return
			}
			if err != nil {
				t.Fatalf("DownloadFile: %v", err)
			}
			defer rc.Close()
			got, _ := io.ReadAll(rc)
			if string(got) != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestDownloadFileInvalidSource(t *testing.T) {
	dir := t.TempDir()
	logger := testLogger()
	d := NewDownload(dir, "t", logger)

	if _, err := d.DownloadFile(context.Background(), "missing.bin", "", 0, 0, "", true, "t", logger); err == nil {
		t.Fatal("expected error for missing file")
	}

	if err := os.Mkdir(filepath.Join(dir, "sub"), 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DownloadFile(context.Background(), "sub", "", 0, 0, "", true, "t", logger); err == nil {
		t.Fatal("expected error for directory")
	}

	writeTemp(t, dir, "empty.bin", nil)
	if _, err := d.DownloadFile(context.Background(), "empty.bin", "", 0, 0, "", true, "t", logger); err == nil {
		t.Fatal("expected error for empty file")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := d.DownloadFile(ctx, "empty.bin", "", 0, 0, "", true, "t", logger); err == nil {
		t.Fatal("expected error for canceled context")
	}
}
