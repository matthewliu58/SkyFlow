package remote

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"client-plugin/util"
)

// fakeSSH is an in-process SSH server emulating the commands used by
// GetSize/Download: uname -s, stat -c %s / stat -f %z, and dd.
type fakeSSH struct {
	files     map[string][]byte // keyed by absolute remote path
	system    string            // "Linux" or "Darwin"
	unameFail bool              // force uname to fail (exercises stat fallback)
	overshoot int64             // extra bytes dd emits past the requested range
}

func (f *fakeSSH) run(cmd string) ([]byte, uint32) {
	switch {
	case cmd == "uname -s":
		if f.unameFail {
			return []byte("uname: broken\n"), 1
		}
		return []byte(f.system + "\n"), 0
	case strings.HasPrefix(cmd, "stat -c %s "), strings.HasPrefix(cmd, "stat -f %z "):
		linuxStyle := strings.HasPrefix(cmd, "stat -c %s ")
		if (f.system == "Linux") != linuxStyle {
			return []byte("stat: illegal option\n"), 1
		}
		path := strings.Trim(strings.SplitN(cmd, "'", 2)[1], "'")
		data, ok := f.files[path]
		if !ok {
			return []byte("stat: cannot statx: No such file or directory\n"), 1
		}
		return []byte(strconv.Itoa(len(data)) + "\n"), 0
	case strings.HasPrefix(cmd, "dd "):
		var ifPath, bs string
		var skip, count int64
		var skipBytes, countBytes bool
		for _, kv := range strings.Fields(cmd)[1:] {
			parts := strings.SplitN(kv, "=", 2)
			if len(parts) != 2 {
				continue
			}
			switch parts[0] {
			case "if":
				ifPath = parts[1]
			case "bs":
				bs = parts[1]
			case "iflag":
				for _, flag := range strings.Split(parts[1], ",") {
					switch flag {
					case "skip_bytes":
						skipBytes = true
					case "count_bytes":
						countBytes = true
					}
				}
			case "skip":
				skip, _ = strconv.ParseInt(parts[1], 10, 64)
			case "count":
				count, _ = strconv.ParseInt(parts[1], 10, 64)
			}
		}
		data, ok := f.files[ifPath]
		if !ok {
			return []byte("dd: failed to open: No such file or directory\n"), 1
		}
		bsBytes, err := util.ParseBsToBytes(bs)
		if err != nil || bsBytes <= 0 {
			return []byte("dd: invalid bs\n"), 1
		}
		// GNU dd semantics: skip and count are block counts unless
		// iflag=skip_bytes / count_bytes turns them into byte counts.
		start := skip
		if !skipBytes {
			start = skip * bsBytes
		}
		length := count
		if !countBytes {
			length = count * bsBytes
		}
		end := start + length + f.overshoot
		if start > int64(len(data)) {
			start = int64(len(data))
		}
		if end > int64(len(data)) {
			end = int64(len(data))
		}
		if end < start {
			end = start
		}
		return data[start:end], 0
	default:
		return []byte("command not found\n"), 127
	}
}

func (f *fakeSSH) handleConn(c net.Conn, cfg *ssh.ServerConfig) {
	sconn, chans, reqs, err := ssh.NewServerConn(c, cfg)
	if err != nil {
		_ = c.Close()
		return
	}
	defer sconn.Close()
	go ssh.DiscardRequests(reqs)
	for newCh := range chans {
		if newCh.ChannelType() != "session" {
			_ = newCh.Reject(ssh.UnknownChannelType, "unsupported")
			continue
		}
		ch, requests, err := newCh.Accept()
		if err != nil {
			continue
		}
		go func() {
			defer ch.Close()
			for req := range requests {
				if req.Type != "exec" {
					if req.WantReply {
						_ = req.Reply(false, nil)
					}
					continue
				}
				var payload struct{ Cmd string }
				_ = ssh.Unmarshal(req.Payload, &payload)
				_ = req.Reply(true, nil)
				out, code := f.run(payload.Cmd)
				_, _ = ch.Write(out)
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{code}))
				// Close the channel like a real sshd: Session.Wait only returns
				// once the request channel is closed. A client-side session.Close
				// afterwards may return io.EOF (x/crypto/ssh semantics).
				return
			}
		}()
	}
}

func newFakeSSHServer(t *testing.T, f *fakeSSH) string {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &ssh.ServerConfig{
		PasswordCallback: func(md ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
			if string(pass) == "pw" {
				return nil, nil
			}
			return nil, fmt.Errorf("password denied")
		},
	}
	cfg.AddHostKey(signer)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go f.handleConn(conn, cfg)
		}
	}()
	return ln.Addr().String()
}

// ---------------- get-size.go ----------------

func TestGetFileSizeSSH(t *testing.T) {
	data := bytes.Repeat([]byte("x"), 4096)
	for _, system := range []string{"Linux", "Darwin"} {
		t.Run(system, func(t *testing.T) {
			addr := newFakeSSHServer(t, &fakeSSH{
				files: map[string][]byte{"/remote/obj.bin": data}, system: system,
			})
			logger := testLogger()
			gs := NewGetSize("u", addr, "pw", "/remote", "t", logger)

			size, err := gs.GetFileSize(context.Background(), "obj.bin", "t", logger)
			if err != nil || size != 4096 {
				t.Fatalf("size=%d err=%v, want 4096/nil", size, err)
			}

			if _, err := gs.GetFileSize(context.Background(), "missing.bin", "t", logger); err == nil {
				t.Fatal("expected missing-file error")
			}
		})
	}
}

func TestGetFileSizeStatFallback(t *testing.T) {
	// uname fails -> defaults to Linux stat -> Darwin rejects it -> fallback
	// to BSD stat must succeed.
	addr := newFakeSSHServer(t, &fakeSSH{
		files:     map[string][]byte{"/remote/obj.bin": []byte("abc")},
		system:    "Darwin",
		unameFail: true,
	})
	logger := testLogger()
	gs := NewGetSize("u", addr, "pw", "/remote", "t", logger)
	size, err := gs.GetFileSize(context.Background(), "obj.bin", "t", logger)
	if err != nil || size != 3 {
		t.Fatalf("size=%d err=%v, want 3/nil (fallback path)", size, err)
	}
}

func TestGetFileSizeErrors(t *testing.T) {
	logger := testLogger()
	gs := NewGetSize("u", "127.0.0.1:1", "pw", "/remote", "t", logger)
	if _, err := gs.GetFileSize(context.Background(), "obj.bin", "t", logger); err == nil {
		t.Fatal("expected dial error")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := gs.GetFileSize(ctx, "obj.bin", "t", logger); err == nil {
		t.Fatal("expected canceled error")
	}

	addr := newFakeSSHServer(t, &fakeSSH{files: map[string][]byte{}, system: "Linux"})
	badAuth := NewGetSize("u", addr, "wrong", "/remote", "t", logger)
	if _, err := badAuth.GetFileSize(context.Background(), "obj.bin", "t", logger); err == nil {
		t.Fatal("expected auth error")
	}
}

// ---------------- download.go ----------------

func TestDownloadFileMemorySSH(t *testing.T) {
	data := []byte("0123456789")
	addr := newFakeSSHServer(t, &fakeSSH{
		files: map[string][]byte{"/remote/obj.bin": data}, system: "Linux",
	})
	logger := testLogger()
	d := NewDownload("u", addr, "pw", "/remote", t.TempDir(), "t", logger)

	// length<=0 -> query size via stat, then dd whole file.
	rc, err := d.DownloadFile(context.Background(), "obj.bin", "", 0, 0, "", true, "t", logger)
	if err != nil {
		t.Fatalf("DownloadFile: %v", err)
	}
	got, _ := io.ReadAll(rc)
	if !bytes.Equal(got, data) {
		t.Fatalf("full read = %q", got)
	}
	if err := rc.Close(); err != nil && !strings.Contains(err.Error(), "EOF") {
		// After the server closes the channel (normal sshd teardown),
		// x/crypto/ssh session.Close may report EOF; anything else is a bug.
		t.Fatalf("Close: %v", err)
	}

	// Explicit range with bs=1: skip=2 count=3 -> "234".
	rc, err = d.DownloadFile(context.Background(), "obj.bin", "", 2, 3, "1", true, "t", logger)
	if err != nil {
		t.Fatalf("range DownloadFile: %v", err)
	}
	got, _ = io.ReadAll(rc)
	rc.Close()
	if string(got) != "234" {
		t.Fatalf("range read = %q, want 234", got)
	}
}

func TestDownloadFileDiskSSH(t *testing.T) {
	data := []byte("remote-disk-content")
	addr := newFakeSSHServer(t, &fakeSSH{
		files: map[string][]byte{"/remote/obj.bin": data}, system: "Linux",
	})
	dir := t.TempDir()
	logger := testLogger()
	d := NewDownload("u", addr, "pw", "/remote", dir, "t", logger)

	rc, err := d.DownloadFile(context.Background(), "obj.bin", "local.bin", 0, 0, "", false, "t", logger)
	if err != nil {
		t.Fatalf("DownloadFile: %v", err)
	}
	defer rc.Close()
	got, _ := io.ReadAll(rc)
	if !bytes.Equal(got, data) {
		t.Fatalf("disk read = %q", got)
	}
	onDisk, err := os.ReadFile(filepath.Join(dir, "local.bin"))
	if err != nil || !bytes.Equal(onDisk, data) {
		t.Fatalf("local file mismatch: %v", err)
	}
}

func TestDownloadFileErrorsSSH(t *testing.T) {
	addr := newFakeSSHServer(t, &fakeSSH{
		files: map[string][]byte{"/remote/obj.bin": []byte("data")}, system: "Linux",
	})
	logger := testLogger()
	d := NewDownload("u", addr, "pw", "/remote", t.TempDir(), "t", logger)

	if _, err := d.DownloadFile(context.Background(), "obj.bin", "", -1, 5, "", true, "t", logger); err == nil {
		t.Fatal("expected negative-start error")
	}
	// bs no longer feeds the dd offsets (they are byte-exact), so a bogus bs
	// argument is ignored instead of failing the read.
	rc, err := d.DownloadFile(context.Background(), "obj.bin", "", 0, 5, "abc", true, "t", logger)
	if err != nil {
		t.Fatalf("a bogus bs argument must be ignored: %v", err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if string(got) != "data" {
		t.Fatalf("read = %q, want data", got)
	}
	if _, err := d.DownloadFile(context.Background(), "missing.bin", "", 0, 0, "", true, "t", logger); err == nil {
		t.Fatal("expected missing-file error (size query)")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := d.DownloadFile(ctx, "obj.bin", "", 0, 0, "", true, "t", logger); err == nil {
		t.Fatal("expected canceled error")
	}

	bad := NewDownload("u", "127.0.0.1:1", "pw", "/remote", t.TempDir(), "t", logger)
	if _, err := bad.DownloadFile(context.Background(), "obj.bin", "", 0, 5, "1", true, "t", logger); err == nil {
		t.Fatal("expected dial error")
	}
}

// A weight-split large file hands dd an offset that is not a multiple of any
// block size. Block-based skip/count floors the start and rounds the count up,
// so the range comes back shifted and over-long with no error at all.
func TestDownloadFileUnalignedOffsetSSH(t *testing.T) {
	data := []byte("0123456789abcdef")
	addr := newFakeSSHServer(t, &fakeSSH{
		files: map[string][]byte{"/remote/obj.bin": data}, system: "Linux",
	})
	logger := testLogger()
	d := NewDownload("u", addr, "pw", "/remote", t.TempDir(), "t", logger)

	for _, bs := range []string{"", "1", "256M"} {
		t.Run("bs="+bs, func(t *testing.T) {
			rc, err := d.DownloadFile(context.Background(), "obj.bin", "", 3, 5, bs, true, "t", logger)
			if err != nil {
				t.Fatalf("DownloadFile: %v", err)
			}
			got, _ := io.ReadAll(rc)
			rc.Close()
			if string(got) != "34567" {
				t.Fatalf("unaligned read = %q, want 34567", got)
			}
		})
	}
}

// A dd that emits more than the requested range must not extend the part:
// both the in-memory reader and the disk copy are capped at the length.
func TestDownloadFileCapsOvershootSSH(t *testing.T) {
	data := []byte("0123456789abcdef")
	addr := newFakeSSHServer(t, &fakeSSH{
		files:     map[string][]byte{"/remote/obj.bin": data},
		system:    "Linux",
		overshoot: 6,
	})
	logger := testLogger()
	dir := t.TempDir()
	d := NewDownload("u", addr, "pw", "/remote", dir, "t", logger)

	rc, err := d.DownloadFile(context.Background(), "obj.bin", "", 2, 4, "", true, "t", logger)
	if err != nil {
		t.Fatalf("in-memory DownloadFile: %v", err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if string(got) != "2345" {
		t.Fatalf("in-memory read = %q, want 2345 (overshoot must be capped)", got)
	}

	rc, err = d.DownloadFile(context.Background(), "obj.bin", "part.bin", 2, 4, "", false, "t", logger)
	if err != nil {
		t.Fatalf("disk DownloadFile: %v", err)
	}
	got, _ = io.ReadAll(rc)
	rc.Close()
	if string(got) != "2345" {
		t.Fatalf("disk read = %q, want 2345", got)
	}
	onDisk, err := os.ReadFile(filepath.Join(dir, "part.bin"))
	if err != nil || string(onDisk) != "2345" {
		t.Fatalf("local file = %q, err=%v, want 2345", onDisk, err)
	}
}
