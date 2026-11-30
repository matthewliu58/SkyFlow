package split

import (
	"client-plugin/util"
	"fmt"
	"io"
	"log/slog"
	"testing"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

const mb = 1 << 20

// collectChunks returns chunk states ordered by index.
func collectChunks(t *testing.T, chunks *util.SafeMap) []*ChunkState {
	t.Helper()
	all := chunks.GetAll()
	out := make([]*ChunkState, 0, len(all))
	for i := 0; i < len(all); i++ {
		v, ok := all[fmt.Sprintf("%d", i)]
		if !ok {
			t.Fatalf("chunk index %d missing", i)
		}
		out = append(out, v.(*ChunkState))
	}
	return out
}

func TestSplitFullRange(t *testing.T) {
	logger := testLogger()
	chunks := util.NewSafeMap()
	size := int64(200 * mb) // min chunk 64MB -> 64+64+64+8

	chunkSize, err := SplitFilebyRange(size, 0, 0, "src.bin", "dst.bin", false, chunks, "t", logger)
	if err != nil {
		t.Fatalf("split: %v", err)
	}
	if chunkSize != 64*mb {
		t.Fatalf("chunkSize = %d, want %d", chunkSize, 64*mb)
	}

	states := collectChunks(t, chunks)
	if len(states) != 4 {
		t.Fatalf("got %d chunks, want 4", len(states))
	}

	var offset int64
	for i, c := range states {
		if c.Offset != offset {
			t.Errorf("chunk %d offset = %d, want %d", i, c.Offset, offset)
		}
		if c.Index != fmt.Sprintf("%d", i) {
			t.Errorf("chunk %d index = %s", i, c.Index)
		}
		wantName := fmt.Sprintf("dst.bin.part.%05d", i)
		if c.ObjectName != wantName {
			t.Errorf("chunk %d objectName = %s, want %s", i, c.ObjectName, wantName)
		}
		if c.FileName != "src.bin" || c.NewFileName != "dst.bin" {
			t.Errorf("chunk %d file names not propagated", i)
		}
		if c.Acked != 0 {
			t.Errorf("chunk %d initial Acked = %d, want 0", i, c.Acked)
		}
		offset += c.Size
	}
	if offset != size {
		t.Fatalf("chunks cover %d bytes, want %d", offset, size)
	}
	if states[3].Size != 8*mb {
		t.Fatalf("last chunk size = %d, want %d", states[3].Size, 8*mb)
	}
}

func TestSplitPartialRange(t *testing.T) {
	logger := testLogger()
	chunks := util.NewSafeMap()
	size := int64(200 * mb)
	start := int64(10 * mb)
	length := int64(100 * mb) // [10MB, 110MB) -> 64MB + 36MB

	if _, err := SplitFilebyRange(size, start, length, "src", "dst", false, chunks, "t", logger); err != nil {
		t.Fatalf("split: %v", err)
	}
	states := collectChunks(t, chunks)
	if len(states) != 2 {
		t.Fatalf("got %d chunks, want 2", len(states))
	}
	if states[0].Offset != start || states[0].Size != 64*mb {
		t.Errorf("first chunk = offset %d size %d", states[0].Offset, states[0].Size)
	}
	if states[1].Offset != start+64*mb || states[1].Size != 36*mb {
		t.Errorf("second chunk = offset %d size %d", states[1].Offset, states[1].Size)
	}
}

func TestSplitRangeTruncatedToFileSize(t *testing.T) {
	logger := testLogger()
	chunks := util.NewSafeMap()
	size := int64(200 * mb)

	// start+length exceeds file size -> truncated to file end
	if _, err := SplitFilebyRange(size, 150*mb, 100*mb, "src", "dst", false, chunks, "t", logger); err != nil {
		t.Fatalf("split: %v", err)
	}
	states := collectChunks(t, chunks)
	if len(states) != 1 {
		t.Fatalf("got %d chunks, want 1", len(states))
	}
	if states[0].Size != 50*mb {
		t.Fatalf("chunk size = %d, want %d", states[0].Size, 50*mb)
	}
}

func TestSplitNoSplit(t *testing.T) {
	logger := testLogger()
	chunks := util.NewSafeMap()
	size := int64(200 * mb)

	got, err := SplitFilebyRange(size, 10*mb, 100*mb, "src", "dst", true, chunks, "t", logger)
	if err != nil {
		t.Fatalf("split: %v", err)
	}
	if got != 100*mb {
		t.Fatalf("no-split return = %d, want effective length %d", got, 100*mb)
	}
	if chunks.Len() != 1 {
		t.Fatalf("got %d chunks, want 1", chunks.Len())
	}
	c := collectChunks(t, chunks)[0]
	if c.Offset != 10*mb || c.Size != 100*mb {
		t.Fatalf("chunk = offset %d size %d", c.Offset, c.Size)
	}
}

func TestSplitValidation(t *testing.T) {
	logger := testLogger()
	size := int64(100 * mb)

	cases := []struct {
		name          string
		start, length int64
	}{
		{"negative start", -1, 0},
		{"start equals size", size, 0},
		{"start beyond size", size + 1, 10},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			chunks := util.NewSafeMap()
			if _, err := SplitFilebyRange(size, tc.start, tc.length, "src", "dst", false, chunks, "t", logger); err == nil {
				t.Fatal("expected validation error")
			}
			if chunks.Len() != 0 {
				t.Fatal("no chunks should be created on validation failure")
			}
		})
	}
}
