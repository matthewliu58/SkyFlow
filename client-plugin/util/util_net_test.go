package util

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type stubTransport struct {
	body string
	err  error
}

func (s *stubTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if s.err != nil {
		return nil, s.err
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(s.body)),
		Header:     make(http.Header),
	}, nil
}

func TestGetPublicIP(t *testing.T) {
	old := http.DefaultClient
	t.Cleanup(func() { http.DefaultClient = old })

	http.DefaultClient = &http.Client{Transport: &stubTransport{body: "203.0.113.7\n"}}
	ip, err := GetPublicIP()
	if err != nil || ip != "203.0.113.7" {
		t.Fatalf("ip=%q err=%v, want 203.0.113.7/nil", ip, err)
	}

	http.DefaultClient = &http.Client{Transport: &stubTransport{err: errors.New("offline")}}
	if _, err := GetPublicIP(); err == nil {
		t.Fatal("expected network error")
	}
}

// The 1G and 2G branches of AutoSelectBs are unreachable now that
// AutoSelectChunkSize caps at 512MB; these sizes all clamp to 512M.
func TestAutoSelectBsAllBranches(t *testing.T) {
	cases := []struct {
		size int64
		want string
	}{
		{1280 << 20, "128M"},
		{2560 << 20, "256M"},
		{5 << 30, "512M"},
		{10 << 30, "512M"},
		{40 << 30, "512M"},
	}
	for _, tc := range cases {
		if got := AutoSelectBs(tc.size); got != tc.want {
			t.Errorf("AutoSelectBs(%d) = %q, want %q", tc.size, got, tc.want)
		}
	}
}

// writeServiceAccount builds a syntactically valid service-account JSON whose
// token_uri points at a fake OAuth endpoint, so no real GCP call happens.
func writeServiceAccount(t *testing.T, tokenURI string) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pemKey := pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(key),
	})
	sa := map[string]string{
		"type":           "service_account",
		"project_id":     "test-project",
		"private_key_id": "kid",
		"private_key":    string(pemKey),
		"client_email":   "test@test-project.iam.gserviceaccount.com",
		"token_uri":      tokenURI,
	}
	b, _ := json.Marshal(sa)
	path := filepath.Join(t.TempDir(), "sa.json")
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestGetGCPShortToken(t *testing.T) {
	logger := testLogger()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil || r.Form.Get("assertion") == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"fake-token","token_type":"Bearer","expires_in":3600}`)
	}))
	t.Cleanup(srv.Close)

	credFile := writeServiceAccount(t, srv.URL)
	token, err := GetGCPShortToken(context.Background(), credFile, "t", logger)
	if err != nil || token != "fake-token" {
		t.Fatalf("token=%q err=%v, want fake-token/nil", token, err)
	}
}

func TestGetGCPShortTokenErrors(t *testing.T) {
	logger := testLogger()
	ctx := context.Background()

	if _, err := GetGCPShortToken(ctx, "/nonexistent/sa.json", "t", logger); err == nil ||
		!strings.Contains(err.Error(), "read cred file") {
		t.Fatalf("expected read error, got %v", err)
	}

	badPath := filepath.Join(t.TempDir(), "bad.json")
	_ = os.WriteFile(badPath, []byte("{not-json"), 0600)
	if _, err := GetGCPShortToken(ctx, badPath, "t", logger); err == nil ||
		!strings.Contains(err.Error(), "jwt config") {
		t.Fatalf("expected jwt config error, got %v", err)
	}

	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
	}))
	t.Cleanup(failSrv.Close)
	credFile := writeServiceAccount(t, failSrv.URL)
	if _, err := GetGCPShortToken(ctx, credFile, "t", logger); err == nil ||
		!strings.Contains(err.Error(), "get token") {
		t.Fatalf("expected token endpoint error, got %v", err)
	}
}
