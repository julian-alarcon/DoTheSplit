package middleware

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestLoggerNeverLogsSecrets pins the access-log allowlist: credentials in the
// body, query string, Authorization header or cookies must never reach the log.
func TestLoggerNeverLogsSecrets(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	ip, err := NewTrustedProxies(nil)
	require.NoError(t, err)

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
	require.Contains(t, line, "path=/v1/auth/token")
	require.Contains(t, line, "status=401")
	for _, s := range secrets {
		require.NotContains(t, line, s)
	}
	// Every allowlisted key is still emitted.
	for _, key := range []string{"method=", "path=", "status=", "dur=", "ip=", "req_id="} {
		require.Contains(t, line, key)
	}
	require.Equal(t, 1, strings.Count(line, "\n"), "one line per request")
}

// TestLoggerSkipsHealthProbes keeps probes out of the access log.
func TestLoggerSkipsHealthProbes(t *testing.T) {
	var buf bytes.Buffer
	ip, err := NewTrustedProxies(nil)
	require.NoError(t, err)
	h := Logger(slog.New(slog.NewTextHandler(&buf, nil)), ip)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	for _, p := range []string{"/healthz", "/readyz"} {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", p, nil))
	}
	require.Empty(t, buf.String())
}
