package util

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestAutoSelectChunkSize(t *testing.T) {
	const minChunk = 64 << 20
	const maxChunk = 512 << 20

	cases := []struct {
		name string
		size int64
		want int64
	}{
		{"zero", 0, minChunk},
		{"negative", -100, minChunk},
		{"small file", 1 << 20, minChunk},
		{"640MB", 640 << 20, minChunk},
		{"100GB capped", 100 << 30, maxChunk},
		{"1TB capped", 1 << 40, maxChunk},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := AutoSelectChunkSize(tc.size); got != tc.want {
				t.Fatalf("AutoSelectChunkSize(%d) = %d, want %d", tc.size, got, tc.want)
			}
		})
	}

	// Property: result is always a power of 2 within [64MB, 512MB]
	for _, size := range []int64{1, 1 << 20, 100 << 20, 1 << 30, 10 << 30, 100 << 30, 1 << 40} {
		got := AutoSelectChunkSize(size)
		if got < minChunk || got > maxChunk {
			t.Errorf("size=%d: chunk %d out of [%d, %d]", size, got, minChunk, maxChunk)
		}
		if got&(got-1) != 0 {
			t.Errorf("size=%d: chunk %d is not a power of 2", size, got)
		}
	}
}

func TestAutoSelectBs(t *testing.T) {
	cases := []struct {
		size int64
		want string
	}{
		{0, "64M"},
		{1 << 20, "64M"},
		{1 << 40, "512M"},
	}
	for _, tc := range cases {
		if got := AutoSelectBs(tc.size); got != tc.want {
			t.Errorf("AutoSelectBs(%d) = %q, want %q", tc.size, got, tc.want)
		}
	}
}

func TestParseBsToBytes(t *testing.T) {
	cases := []struct {
		in      string
		want    int64
		wantErr bool
	}{
		{"64M", 64 << 20, false},
		{"512mb", 512 << 20, false},
		{"2G", 2 << 30, false},
		{"1gb", 1 << 30, false},
		{"1kb", 1024, false},
		{"1t", 1 << 40, false},
		{"1024", 1024, false},
		{" 8m ", 8 << 20, false},
		{"", 0, true},
		{"abc", 0, true},
		{"M", 0, true},
	}
	for _, tc := range cases {
		got, err := ParseBsToBytes(tc.in)
		if (err != nil) != tc.wantErr {
			t.Errorf("ParseBsToBytes(%q) err = %v, wantErr %v", tc.in, err, tc.wantErr)
			continue
		}
		if !tc.wantErr && got != tc.want {
			t.Errorf("ParseBsToBytes(%q) = %d, want %d", tc.in, got, tc.want)
		}
	}
}

func TestSortPartStrings(t *testing.T) {
	in := []string{"f.part.10", "f.part.2", "f.part.00001"}
	orig := append([]string(nil), in...)

	got := SortPartStrings(in)
	want := []string{"f.part.00001", "f.part.2", "f.part.10"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("SortPartStrings = %v, want %v", got, want)
		}
	}
	// input slice must not be mutated
	for i := range orig {
		if in[i] != orig[i] {
			t.Fatalf("input slice mutated: %v", in)
		}
	}

	// malformed names must not panic
	SortPartStrings([]string{"bad", "x.part.abc", "a.part.3"})
}

func TestGenerateRandomLetters(t *testing.T) {
	for _, n := range []int{0, 1, 5, 32} {
		got := GenerateRandomLetters(n)
		if len(got) != n {
			t.Errorf("length = %d, want %d", len(got), n)
		}
		for _, ch := range got {
			if !((ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z')) {
				t.Errorf("non-letter char %q in %q", ch, got)
			}
		}
	}
}

func TestReplaceUploadURLHost(t *testing.T) {
	cases := []struct {
		url     string
		hop     string
		want    string
		wantErr bool
	}{
		{"http://dest:8080/api/v1/chunk/upload", "1.2.3.4:9000", "http://1.2.3.4:9000/api/v1/chunk/upload", false},
		{"dest:8080/upload", "hop:1", "hop:1/upload", false},
		{"https://dest/upload?a=b", "hop:2", "https://hop:2/upload?a=b", false},
		{"", "hop", "", true},
		{"http://dest", "", "", true},
	}
	for _, tc := range cases {
		got, err := ReplaceUploadURLHost(tc.url, tc.hop)
		if (err != nil) != tc.wantErr {
			t.Errorf("ReplaceUploadURLHost(%q, %q) err = %v, wantErr %v", tc.url, tc.hop, err, tc.wantErr)
			continue
		}
		if !tc.wantErr && got != tc.want {
			t.Errorf("ReplaceUploadURLHost(%q, %q) = %q, want %q", tc.url, tc.hop, got, tc.want)
		}
	}
}

func TestDeleteFilesInDir(t *testing.T) {
	logger := testLogger()
	dir := t.TempDir()
	for _, name := range []string{"a", "b"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
	}

	if err := DeleteFilesInDir(dir, []string{"a", "b"}, "t", logger); err != nil {
		t.Fatalf("delete existing files: %v", err)
	}
	for _, name := range []string{"a", "b"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("file %s still exists", name)
		}
	}

	// missing file -> error, but other files still deleted
	_ = os.WriteFile(filepath.Join(dir, "c"), []byte("x"), 0644)
	if err := DeleteFilesInDir(dir, []string{"missing", "c"}, "t", logger); err == nil {
		t.Error("expected error for missing file")
	}
	if _, err := os.Stat(filepath.Join(dir, "c")); !os.IsNotExist(err) {
		t.Error("file c should have been deleted")
	}

	// invalid params
	if err := DeleteFilesInDir("", []string{"a"}, "t", logger); err == nil {
		t.Error("expected error for empty dir")
	}
	if err := DeleteFilesInDir(dir, nil, "t", logger); err == nil {
		t.Error("expected error for empty file list")
	}
	if err := DeleteFilesInDir(filepath.Join(dir, "not-exist"), []string{"a"}, "t", logger); err == nil {
		t.Error("expected error for non-existent dir")
	}
}
