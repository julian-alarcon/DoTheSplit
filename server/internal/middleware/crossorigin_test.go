package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestCrossOrigin pins the CSRF policy for the cookie-authenticated routes.
func TestCrossOrigin(t *testing.T) {
	m, err := CrossOrigin("https://dts.example", "capacitor://localhost,https://localhost")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	h := m(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))

	for _, tc := range []struct {
		name, method, site, origin string
		want                       int
	}{
		{"same-origin browser", "POST", "same-origin", "http://api.test", http.StatusNoContent},
		{"native client, no headers", "POST", "", "", http.StatusNoContent},
		{"cross-site attacker", "POST", "cross-site", "https://evil.example", http.StatusForbidden},
		{"same-site subdomain attacker", "POST", "same-site", "https://evil.dts.example", http.StatusForbidden},
		{"old browser, Origin only", "POST", "", "https://evil.example", http.StatusForbidden},
		{"trusted web origin", "POST", "cross-site", "https://dts.example", http.StatusNoContent},
		{"trusted capacitor origin", "POST", "cross-site", "capacitor://localhost", http.StatusNoContent},
		{"safe method always allowed", "GET", "cross-site", "https://evil.example", http.StatusNoContent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, "http://api.test/v1/auth/refresh", nil)
			if tc.site != "" {
				req.Header.Set("Sec-Fetch-Site", tc.site)
			}
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("rec.Code = %v, want %v", rec.Code, tc.want)
			}
			if tc.want == http.StatusForbidden {
				const want = `{"code":"cross_origin","message":"cross-origin request rejected"}`
				if got := rec.Body.String(); got != want {
					t.Fatalf("body = %s, want %s", got, want)
				}
			}
		})
	}

	_, err = CrossOrigin("not a url")
	if err == nil {
		t.Fatalf("a malformed trusted origin must fail at startup: err: expected an error, got nil")
	}
}
