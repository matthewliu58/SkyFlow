package scaling

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	em "control-plane/pkg/envoy-manager"
)

// Regression: a decodable JSON body used to count as success even when the
// handler reported code 400/500; and the Action header must reach the handler.
func TestSendAddTargetIpsRequestChecksCode(t *testing.T) {
	tests := []struct {
		code    int
		wantErr bool
	}{
		{200, false},
		{0, false},
		{400, true},
		{500, true},
	}
	for _, tc := range tests {
		t.Run(fmt.Sprint(tc.code), func(t *testing.T) {
			var gotAction string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotAction = r.Header.Get("Action")
				fmt.Fprintf(w, `{"code":%d,"message":"m","data":null}`, tc.code)
			}))
			defer srv.Close()

			old := envoyCfgSetTargetIpsURL
			envoyCfgSetTargetIpsURL = srv.URL
			defer func() { envoyCfgSetTargetIpsURL = old }()

			_, err := sendAddTargetIpsRequest([]em.EnvoyTargetAddr{{IP: "1.2.3.4", Port: 8095}}, "add", "t", fsmLogger())
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), "rejected") {
					t.Fatalf("err = %v, want rejection for code %d", err, tc.code)
				}
			} else if err != nil {
				t.Fatalf("code %d must succeed: %v", tc.code, err)
			}
			if gotAction != "add" {
				t.Fatalf("Action header = %q, want add", gotAction)
			}
		})
	}
}
