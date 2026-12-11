package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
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
		if got := h.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Fatalf(`h.Get("X-Content-Type-Options") = %q, want %q`, got, "nosniff")
		}
		if got := h.Get("Referrer-Policy"); got != "no-referrer" {
			t.Fatalf(`h.Get("Referrer-Policy") = %q, want %q`, got, "no-referrer")
		}
		if got := h.Get("X-Frame-Options"); got != "DENY" {
			t.Fatalf(`h.Get("X-Frame-Options") = %q, want %q`, got, "DENY")
		}
		if secure {
			if got := h.Get("Strict-Transport-Security"); got != "max-age=31536000" {
				t.Fatalf(`h.Get("Strict-Transport-Security") = %q, want %q`, got, "max-age=31536000")
			}
		} else {
			if got := h.Values("Strict-Transport-Security"); len(got) != 0 {
				t.Fatalf(`no HSTS without COOKIE_SECURE: h.Values("Strict-Transport-Security") = %v, want empty`, got)
			}
		}
	}
}
