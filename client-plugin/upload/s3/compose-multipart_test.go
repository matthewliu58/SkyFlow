package s3

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

func newRouterForTest(t *testing.T, mode, endpoint string) *ComposeRouter {
	t.Helper()
	return NewComposeWithMode(mode, "bkt", "us-east-1", "ak", "sk", endpoint, true, "t", testLogger())
}

func TestNormalizeComposeMode(t *testing.T) {
	cases := map[string]string{
		"":            ComposeModeAuto,
		"auto":        ComposeModeAuto,
		"client":      ComposeModeClient,
		"CLIENT":      ComposeModeClient,
		" multipart ": ComposeModeMultipart,
		"Multipart":   ComposeModeMultipart,
		"nonexistent": ComposeModeAuto,
	}
	for in, want := range cases {
		if got := normalizeComposeMode(in); got != want {
			t.Errorf("normalizeComposeMode(%q) = %q, want %q", in, got, want)
		}
	}
}

// Server-side copy: chunks are never read back, so no client traffic and no
// local temp file. The merged object must be the concatenation of the parts.
func TestMultipartComposeMergesParts(t *testing.T) {
	srv, f := newFakeS3Server(t, map[string][]byte{
		"f.part.0": []byte("AAAA"),
		"f.part.1": []byte("BBBB"),
		"f.part.2": []byte("CCCC"),
	})
	r := newRouterForTest(t, ComposeModeMultipart, srv.URL)
	parts := []string{"f.part.0", "f.part.1", "f.part.2"}

	if err := r.ComposeFile(context.Background(), "f.bin", parts, "t", testLogger()); err != nil {
		t.Fatalf("ComposeFile: %v", err)
	}
	data, ok := f.get("f.bin")
	if !ok || string(data) != "AAAABBBBCCCC" {
		t.Fatalf("merged object = %q ok=%v, want AAAABBBBCCCC", data, ok)
	}
	for _, p := range parts {
		if _, exists := f.get(p); exists {
			t.Errorf("part %s should be deleted after compose", p)
		}
	}
	calls, open := f.stats()
	if calls != len(parts) {
		t.Errorf("UploadPartCopy calls = %d, want %d", calls, len(parts))
	}
	if open != 0 {
		t.Errorf("multipart uploads left open = %d, want 0", open)
	}
	if aborted := f.abortedIDs(); len(aborted) != 0 {
		t.Errorf("successful compose must not abort, got %v", aborted)
	}
}

// A chunk that cannot be copied aborts the incomplete upload instead of leaving
// it dangling for lifecycle rules to reap.
func TestMultipartComposeAbortsOnPartCopyFailure(t *testing.T) {
	srv, f := newFakeS3Server(t, map[string][]byte{
		"f.part.0": []byte("AAAA"),
		// f.part.1 is missing on purpose -> UploadPartCopy answers 404
	})
	r := newRouterForTest(t, ComposeModeMultipart, srv.URL)

	err := r.ComposeFile(context.Background(), "f.bin", []string{"f.part.0", "f.part.1"}, "t", testLogger())
	if err == nil {
		t.Fatal("expected copy failure")
	}
	if _, ok := f.get("f.bin"); ok {
		t.Error("failed compose must not create the final object")
	}
	if aborted := f.abortedIDs(); len(aborted) != 1 {
		t.Fatalf("aborted uploads = %v, want exactly one", aborted)
	}
	if _, open := f.stats(); open != 0 {
		t.Errorf("multipart uploads left open = %d, want 0", open)
	}
}

// More than 10000 parts cannot be expressed as one multipart upload; fail before
// touching the bucket.
func TestMultipartComposeRejectsTooManyParts(t *testing.T) {
	srv, f := newFakeS3Server(t, map[string][]byte{"f.part.0": []byte("A")})
	r := newRouterForTest(t, ComposeModeMultipart, srv.URL)

	parts := make([]string, maxMultipartParts+1)
	for i := range parts {
		parts[i] = "f.part.0"
	}
	err := r.ComposeFile(context.Background(), "f.bin", parts, "t", testLogger())
	if err == nil || !strings.Contains(err.Error(), "multipart limit") {
		t.Fatalf("expected part-limit error, got %v", err)
	}
	if calls, open := f.stats(); calls != 0 || open != 0 {
		t.Errorf("no multipart request expected, got calls=%d open=%d", calls, open)
	}
}

// A single chunk never exceeds one auto-selected chunk size, so it keeps using
// the legacy CopyObject path (no multipart round-trip needed).
func TestMultipartComposeSingleChunkUsesLegacyCopy(t *testing.T) {
	srv, f := newFakeS3Server(t, map[string][]byte{"f.part.0": []byte("payload")})
	r := newRouterForTest(t, ComposeModeMultipart, srv.URL)

	if err := r.ComposeFile(context.Background(), "f.bin", []string{"f.part.0"}, "t", testLogger()); err != nil {
		t.Fatalf("ComposeFile: %v", err)
	}
	if data, ok := f.get("f.bin"); !ok || string(data) != "payload" {
		t.Fatalf("final object = %q ok=%v", data, ok)
	}
	if calls, _ := f.stats(); calls != 0 {
		t.Errorf("single chunk must not call UploadPartCopy, got %d calls", calls)
	}
}

// client mode must keep working exactly as before: no multipart traffic at all.
func TestComposeRouterClientMode(t *testing.T) {
	srv, f := newFakeS3Server(t, map[string][]byte{
		"f.part.0": []byte("AAAA"),
		"f.part.1": []byte("BBBB"),
	})
	r := newRouterForTest(t, ComposeModeClient, srv.URL)

	if err := r.ComposeFile(context.Background(), "f.bin", []string{"f.part.0", "f.part.1"}, "t", testLogger()); err != nil {
		t.Fatalf("ComposeFile: %v", err)
	}
	if data, ok := f.get("f.bin"); !ok || string(data) != "AAAABBBB" {
		t.Fatalf("final object = %q ok=%v", data, ok)
	}
	if calls, _ := f.stats(); calls != 0 {
		t.Errorf("client mode must not call UploadPartCopy, got %d calls", calls)
	}
}

// auto mode: a backend without UploadPartCopy degrades to the legacy merge.
func TestComposeRouterAutoFallsBackWhenCopyPartUnsupported(t *testing.T) {
	srv, f := newFakeS3Server(t, map[string][]byte{
		"f.part.0": []byte("AAAA"),
		"f.part.1": []byte("BBBB"),
	})
	f.setRejectCopyPart(true)
	r := newRouterForTest(t, ComposeModeAuto, srv.URL)

	if err := r.ComposeFile(context.Background(), "f.bin", []string{"f.part.0", "f.part.1"}, "t", testLogger()); err != nil {
		t.Fatalf("auto mode should fall back and succeed, got %v", err)
	}
	if data, ok := f.get("f.bin"); !ok || string(data) != "AAAABBBB" {
		t.Fatalf("final object = %q ok=%v", data, ok)
	}
	if calls, _ := f.stats(); calls == 0 {
		t.Error("expected the multipart path to be attempted first")
	}
	if _, open := f.stats(); open != 0 {
		t.Error("failed multipart upload must be aborted before falling back")
	}
}

// auto mode also survives non-"unsupported" multipart failures: as long as the
// merged object still fits in one PutObject, the legacy path takes over.
func TestComposeRouterAutoFallsBackOnGenericFailure(t *testing.T) {
	srv, f := newFakeS3Server(t, map[string][]byte{
		"f.part.0": []byte("AAAA"),
		"f.part.1": []byte("BBBB"),
	})
	f.setFailCreateUpload(true)
	r := newRouterForTest(t, ComposeModeAuto, srv.URL)

	if err := r.ComposeFile(context.Background(), "f.bin", []string{"f.part.0", "f.part.1"}, "t", testLogger()); err != nil {
		t.Fatalf("auto mode should fall back and succeed, got %v", err)
	}
	if data, ok := f.get("f.bin"); !ok || string(data) != "AAAABBBB" {
		t.Fatalf("final object = %q ok=%v", data, ok)
	}
}

// multipart mode is explicit: an unsupported backend is an error, never a
// silent fallback.
func TestComposeRouterMultipartModeDoesNotFallBack(t *testing.T) {
	srv, f := newFakeS3Server(t, map[string][]byte{
		"f.part.0": []byte("AAAA"),
		"f.part.1": []byte("BBBB"),
	})
	f.setRejectCopyPart(true)
	r := newRouterForTest(t, ComposeModeMultipart, srv.URL)

	err := r.ComposeFile(context.Background(), "f.bin", []string{"f.part.0", "f.part.1"}, "t", testLogger())
	if err == nil {
		t.Fatal("expected an error when UploadPartCopy is unsupported")
	}
	if _, ok := f.get("f.bin"); ok {
		t.Error("no final object expected")
	}
}

func TestIsUnsupportedCopyError(t *testing.T) {
	if isUnsupportedCopyError(context.Canceled) {
		t.Error("context errors must not be treated as unsupported backends")
	}
}

// The caller passes the merge context (util.MergeTimeout, 30s), which fits a
// metadata-only compose. UploadPartCopy moves bytes server-side once per part,
// so a merge context that dies mid-copy must not abort the run: every chunk is
// already in the bucket.
func TestMultipartComposeOutlivesCanceledMergeContext(t *testing.T) {
	srv, f := newFakeS3Server(t, map[string][]byte{
		"f.part.0": []byte("AAAA"),
		"f.part.1": []byte("BBBB"),
	})
	r := newRouterForTest(t, ComposeModeMultipart, srv.URL)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.setOnCopyPart(func() { cancel() })

	if err := r.ComposeFile(ctx, "f.bin", []string{"f.part.0", "f.part.1"}, "t", testLogger()); err != nil {
		t.Fatalf("a merge context canceled mid-copy must not abort the run: %v", err)
	}
	if data, ok := f.get("f.bin"); !ok || string(data) != "AAAABBBB" {
		t.Fatalf("merged object = %q ok=%v, want AAAABBBB", data, ok)
	}
}

// UploadPartCopy runs concurrently. S3 accepts the parts of one upload in any
// order but requires CompleteMultipartUpload to list them by ascending part
// number, so collecting the results in completion order would merge the object
// wrong. Part 1 is answered last, which makes finish order differ from part
// order and gives the assertion something to catch.
func TestMultipartComposeKeepsPartOrderUnderConcurrency(t *testing.T) {
	const partCount = 20
	objects := make(map[string][]byte, partCount)
	parts := make([]string, 0, partCount)
	var want []byte
	for i := 0; i < partCount; i++ {
		name := fmt.Sprintf("f.part.%02d", i)
		body := bytes.Repeat([]byte{byte('a' + i)}, 4)
		objects[name] = body
		parts = append(parts, name)
		want = append(want, body...)
	}
	srv, f := newFakeS3Server(t, objects)
	f.setCopyPartDelay(func(partNumber int32) time.Duration {
		if partNumber == 1 {
			return 500 * time.Millisecond
		}
		return 0
	})
	r := newRouterForTest(t, ComposeModeMultipart, srv.URL)

	if err := r.ComposeFile(context.Background(), "f.bin", parts, "t", testLogger()); err != nil {
		t.Fatalf("ComposeFile: %v", err)
	}
	data, ok := f.get("f.bin")
	if !ok {
		t.Fatal("merged object missing")
	}
	if !bytes.Equal(data, want) {
		t.Fatalf("merged object = %q, want %q", data, want)
	}
	if calls, open := f.stats(); calls != partCount || open != 0 {
		t.Errorf("UploadPartCopy calls = %d open uploads = %d, want %d and 0", calls, open, partCount)
	}
}
