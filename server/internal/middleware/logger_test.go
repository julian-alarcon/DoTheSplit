package middleware

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestLoggerNeverLogsSecrets pins the access-log allowlist: credentials in the
// body, query string, Authorization header or cookies must never reach the log.
func TestLoggerNeverLogsSecrets(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	ip, err := NewTrustedProxies(nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	h := Logger(logger, ip)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	secrets := []string{"alice@test.dev", "hunter2hunter2", "access.jwt.value", "refresh-cookie-value", "query-token-value"}
	body := `{"email":"alice@test.dev","password":"hunter2hunter2"}`
	req := httptest.NewRequest("POST", "/v1/auth/token?token=query-token-value", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer access.jwt.value")
	req.AddCookie(&http.Cookie{Name: "dts_refresh", Value: "refresh-cookie-value"})
	h.ServeHTTP(httptest.NewRecorder(), req)

	line := buf.String()
	if !strings.Contains(line, "path=/v1/auth/token") {
		t.Fatalf("line = %q, want it to contain %v", line, "path=/v1/auth/token")
	}
	if !strings.Contains(line, "status=401") {
		t.Fatalf("line = %q, want it to contain %v", line, "status=401")
	}
	for _, s := range secrets {
		if strings.Contains(line, s) {
			t.Fatalf("line = %q, want it not to contain %v", line, s)
		}
	}
	// Every allowlisted key is still emitted.
	for _, key := range []string{"method=", "path=", "status=", "dur=", "ip=", "req_id="} {
		if !strings.Contains(line, key) {
			t.Fatalf("line = %q, want it to contain %v", line, key)
		}
	}
	if got := strings.Count(line, "\n"); got != 1 {
		t.Fatalf("one line per request: strings.Count(line, \"\\n\") = %v, want %v", got, 1)
	}
}

// TestLoggerSkipsHealthProbes keeps probes out of the access log.
func TestLoggerSkipsHealthProbes(t *testing.T) {
	var buf bytes.Buffer
	ip, err := NewTrustedProxies(nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	h := Logger(slog.New(slog.NewTextHandler(&buf, nil)), ip)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	for _, p := range []string{"/healthz", "/readyz"} {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", p, nil))
	}
	if got := buf.String(); got != "" {
		t.Fatalf("buf.String() = %v, want empty", got)
	}
}
