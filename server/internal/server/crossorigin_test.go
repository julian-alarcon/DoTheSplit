package server_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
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
	require.Equal(t, http.StatusOK, resp.StatusCode)
	rc := refreshCookie(resp)
	require.NotNil(t, rc)

	send := func(path, site string) *http.Response {
		req, err := http.NewRequest("POST", base+path, nil)
		require.NoError(t, err)
		req.AddCookie(rc)
		req.Header.Set("Sec-Fetch-Site", site)
		if site == "cross-site" {
			req.Header.Set("Origin", "https://evil.example")
		}
		resp, err := testHTTPClient.Do(req)
		require.NoError(t, err)
		_ = resp.Body.Close()
		return resp
	}
	for _, path := range []string{"/v1/auth/token/revoke", "/v1/auth/refresh"} {
		resp := send(path, "cross-site")
		require.Equal(t, http.StatusForbidden, resp.StatusCode, path)
		require.Nil(t, refreshCookie(resp), "a rejected request must not touch the cookie")
	}

	// The forged calls changed nothing: the same cookie still rotates.
	resp = send("/v1/auth/refresh", "same-origin")
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.NotNil(t, refreshCookie(resp))
}
