package turnstile

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestVerifier(t *testing.T) {
	t.Parallel()

	newMockServer := func(status int, body any) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			if body != nil {
				_ = json.NewEncoder(w).Encode(body)
			}
		}))
	}

	okServer := newMockServer(http.StatusOK, Response{
		Success:  true,
		Hostname: "example.com",
		Action:   "login",
	})
	t.Cleanup(okServer.Close)

	failServer := newMockServer(http.StatusOK, Response{
		Success:    false,
		ErrorCodes: []string{"invalid-input-response"},
	})
	t.Cleanup(failServer.Close)

	errStatusServer := newMockServer(http.StatusBadGateway, nil)
	t.Cleanup(errStatusServer.Close)

	tests := []struct {
		name           string
		cfg            Config
		token          string
		remoteIP       string
		expectedAction string
		want           bool
	}{
		{"empty token fails closed", Config{Secret: "live-secret", SiteverifyURL: okServer.URL}, "", "", "", false},
		{"oversized token fails closed", Config{Secret: "live-secret", SiteverifyURL: okServer.URL}, strings.Repeat("a", 2049), "", "", false},
		{"empty secret fails closed by default", Config{Secret: "", SiteverifyURL: okServer.URL}, "tok", "", "", false},
		{"empty secret bypasses in dev", Config{Secret: "", Env: "dev", SiteverifyURL: okServer.URL}, "tok", "", "", true},
		{"test secret bypasses in non-prod", Config{Secret: TestAlwaysPassSecret, Env: "staging", SiteverifyURL: okServer.URL}, "tok", "", "", true},
		{"test secret blocked in prod", Config{Secret: TestAlwaysPassSecret, Env: "production", SiteverifyURL: okServer.URL}, "tok", "", "", false},
		{"valid response passes", Config{Secret: "live-secret", SiteverifyURL: okServer.URL}, "tok", "1.2.3.4", "login", true},
		{"hostname allowlist matches", Config{Secret: "live-secret", AllowedHostnames: []string{"EXAMPLE.COM"}, SiteverifyURL: okServer.URL}, "tok", "", "login", true},
		{"hostname allowlist rejects mismatch", Config{Secret: "live-secret", AllowedHostnames: []string{"other.com"}, SiteverifyURL: okServer.URL}, "tok", "", "login", false},
		{"action mismatch rejected", Config{Secret: "live-secret", SiteverifyURL: okServer.URL}, "tok", "", "register", false},
		{"siteverify false rejected", Config{Secret: "live-secret", SiteverifyURL: failServer.URL}, "tok", "", "", false},
		{"non-200 status rejected", Config{Secret: "live-secret", SiteverifyURL: errStatusServer.URL}, "tok", "", "", false},
	}

	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := NewVerifier(tc.cfg)
			got := v.Verify(context.Background(), tc.token, tc.remoteIP, tc.expectedAction)
			if got != tc.want {
				t.Fatalf("Verify() = %v, want %v", got, tc.want)
			}
		})
	}
}
