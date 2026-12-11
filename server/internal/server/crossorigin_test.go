package server_test

import (
	"net/http"
	"testing"
)

// TestRefreshRejectsCrossSiteForgery: a forged cross-site POST that carries a
// valid dts_refresh cookie must not rotate or revoke it; the legit same-origin
// call still works afterwards.
func TestRefreshRejectsCrossSiteForgery(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL
	registerUser(t, base, "csrf@test.dev", "passwordpassword", "Csrf")
	resp, _ := request(t, "POST", base+"/v1/auth/token", map[string]any{
		"email": "csrf@test.dev", "password": "passwordpassword",
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	rc := refreshCookie(resp)
	if rc == nil {
		t.Fatalf("rc = nil, want non-nil")
	}

	send := func(path, site string) *http.Response {
		req, err := http.NewRequest("POST", base+path, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		req.AddCookie(rc)
		req.Header.Set("Sec-Fetch-Site", site)
		if site == "cross-site" {
			req.Header.Set("Origin", "https://evil.example")
		}
		resp, err := testHTTPClient.Do(req)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		_ = resp.Body.Close()
		return resp
	}
	for _, path := range []string{"/v1/auth/token/revoke", "/v1/auth/refresh"} {
		resp := send(path, "cross-site")
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("%s: resp.StatusCode = %v, want %v", path, resp.StatusCode, http.StatusForbidden)
		}
		if got := refreshCookie(resp); got != nil {
			t.Fatalf("a rejected request must not touch the cookie: refreshCookie(resp) = %v, want nil", got)
		}
	}

	// The forged calls changed nothing: the same cookie still rotates.
	resp = send("/v1/auth/refresh", "same-origin")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	if got := refreshCookie(resp); got == nil {
		t.Fatalf("refreshCookie(resp) = nil, want non-nil")
	}
}
