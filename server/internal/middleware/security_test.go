package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestSecurityHeadersHSTS pins that HSTS is only sent when COOKIE_SECURE is
// on: advertising it over the HTTP-only LAN deployment would lock browsers
// out. The always-on headers are emitted either way.
func TestSecurityHeadersHSTS(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	for _, secure := range []bool{false, true} {
		rec := httptest.NewRecorder()
		SecurityHeaders(secure)(ok).ServeHTTP(rec, httptest.NewRequest("GET", "/v1/me", nil))
		h := rec.Header()
		require.Equal(t, "nosniff", h.Get("X-Content-Type-Options"))
		require.Equal(t, "no-referrer", h.Get("Referrer-Policy"))
		require.Equal(t, "DENY", h.Get("X-Frame-Options"))
		if secure {
			require.Equal(t, "max-age=31536000", h.Get("Strict-Transport-Security"))
		} else {
			require.Empty(t, h.Values("Strict-Transport-Security"), "no HSTS without COOKIE_SECURE")
		}
	}
}
