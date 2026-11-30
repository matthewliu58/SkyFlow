package probing

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestGetProbeTasksSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != ProbingTaskURL {
			t.Errorf("path = %s, want %s", r.URL.Path, ProbingTaskURL)
		}
		_, _ = w.Write([]byte(`{"code":200,"msg":"ok","data":[{"TargetType":"node","Provider":"gcp","IP":"1.2.3.4","Port":8090,"Region":"asia","ID":""}]}`))
	}))
	defer srv.Close()

	tasks, err := GetProbeTasks("t", srv.URL)
	if err != nil {
		t.Fatalf("GetProbeTasks failed: %v", err)
	}
	if len(tasks) != 1 {
		t.Fatalf("len(tasks) = %d, want 1", len(tasks))
	}
	if tasks[0].IP != "1.2.3.4" || tasks[0].Port != 8090 || tasks[0].TargetType != "node" {
		t.Fatalf("task = %+v, want IP 1.2.3.4 Port 8090 TargetType node", tasks[0])
	}
}

// Regression: a hung controller must not stall the probing goroutine forever
// (http.Get with no timeout used to block indefinitely).
func TestGetProbeTasksHungControllerTimesOut(t *testing.T) {
	old := taskClient.Timeout
	taskClient.Timeout = 50 * time.Millisecond
	defer func() { taskClient.Timeout = old }()

	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release // hang past the client timeout
	}))
	defer srv.Close()
	defer close(release)

	start := time.Now()
	_, err := GetProbeTasks("t", srv.URL)
	if err == nil {
		t.Fatal("expected timeout error from hung controller")
	}
	if time.Since(start) > time.Second {
		t.Fatal("fetch did not honor the client timeout")
	}
}

func TestGetProbeTasksAPIError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":500,"msg":"etcd down","data":null}`))
	}))
	defer srv.Close()

	_, err := GetProbeTasks("t", srv.URL)
	if err == nil || !strings.Contains(err.Error(), "api error") {
		t.Fatalf("err = %v, want api error for non-200 code", err)
	}
}

func TestGetProbeTasksBadJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<html>502 Bad Gateway</html>`))
	}))
	defer srv.Close()

	if _, err := GetProbeTasks("t", srv.URL); err == nil {
		t.Fatal("expected parse error for non-JSON response")
	}
}
