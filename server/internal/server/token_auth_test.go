package server_test

import (
	"bytes"
	jsonv2 "encoding/json/v2"
	"net/http"
	"reflect"
	"testing"
)

// bearerRequest issues an authenticated call using an Authorization: Bearer
// header instead of a cookie.
func bearerRequest(t *testing.T, method, url, accessToken string, body any) (*http.Response, map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := jsonv2.MarshalWrite(&buf, body); err != nil {
			t.Fatalf("jsonv2.MarshalWrite(&buf, body): %v", err)
		}
	}
	req, err := http.NewRequest(method, url, &buf)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if accessToken != "" {
		req.Header.Set("Authorization", "Bearer "+accessToken)
	}
	resp, err := testHTTPClient.Do(req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	var out map[string]any
	if resp.Body != nil {
		defer func() { _ = resp.Body.Close() }()
		_ = jsonv2.UnmarshalRead(resp.Body, &out)
	}
	return resp, out
}

// refreshCookie extracts the dts_refresh cookie from a response, or nil.
func refreshCookie(resp *http.Response) *http.Cookie {
	for _, c := range resp.Cookies() {
		if c.Name == "dts_refresh" && c.Value != "" {
			return c
		}
	}
	return nil
}

// TestTokenAuthGoldenPath exercises the full bearer flow: register (so an
// account exists), exchange credentials for a token pair, use the access token
// against an authenticated endpoint, then rotate the refresh token.
func TestTokenAuthGoldenPath(t *testing.T) {
	if testing.Short() {
		t.Skip("integration: needs Docker/testcontainers")
	}
	ts := setup(t)
	base := ts.srv.URL

	user, _ := registerUser(t, base, "ada@test.dev", "passwordpassword", "Ada")

	// Exchange credentials for tokens.
	resp, tok := request(t, "POST", base+"/v1/auth/token", map[string]any{
		"email": "ada@test.dev", "password": "passwordpassword",
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", tok, resp.StatusCode, http.StatusOK)
	}
	access, _ := tok["access_token"].(string)
	if access == "" {
		t.Fatalf("access is empty, want non-empty")
	}
	if tok["token_type"] != "Bearer" {
		t.Fatalf(`tok["token_type"] = %v, want %v`, tok["token_type"], "Bearer")
	}
	if got, _ := tok["expires_in"].(float64); got == 0 {
		t.Fatalf(`tok["expires_in"] = %v, want non-zero`, tok["expires_in"])
	}
	rc := refreshCookie(resp)
	if rc == nil {
		t.Fatalf("refresh cookie must be set: rc = nil, want non-nil")
	}
	if !rc.HttpOnly {
		t.Fatalf("rc.HttpOnly = false, want true")
	}

	// Bearer token authenticates /me.
	resp, me := bearerRequest(t, "GET", base+"/v1/me", access, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", me, resp.StatusCode, http.StatusOK)
	}
	if !reflect.DeepEqual(me["id"], user["id"]) {
		t.Fatalf(`me["id"] = %v, want %v`, me["id"], user["id"])
	}

	// A garbage bearer token is rejected as unauthenticated.
	resp, _ = bearerRequest(t, "GET", base+"/v1/me", "not-a-jwt", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusUnauthorized)
	}

	// Refresh via the cookie rotates and returns a new access token.
	resp2, refreshed := request(t, "POST", base+"/v1/auth/refresh", nil, rc)
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp2.StatusCode = %v, want %v", refreshed, resp2.StatusCode, http.StatusOK)
	}
	access2, _ := refreshed["access_token"].(string)
	if access2 == "" {
		t.Fatalf("access2 is empty, want non-empty")
	}
	rc2 := refreshCookie(resp2)
	if rc2 == nil {
		t.Fatalf("rc2 = nil, want non-nil")
	}
	if rc2.Value == rc.Value {
		t.Fatalf("refresh token must rotate: rc2.Value = %q, want anything else", rc2.Value)
	}

	// The new access token still works.
	resp, _ = bearerRequest(t, "GET", base+"/v1/me", access2, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
}

// TestRefreshReuseRevokesChain asserts that presenting an already-rotated
// refresh token (theft signal) revokes the whole chain: the rotated successor
// stops working too.
func TestRefreshReuseRevokesChain(t *testing.T) {
	if testing.Short() {
		t.Skip("integration: needs Docker/testcontainers")
	}
	ts := setup(t)
	base := ts.srv.URL
	registerUser(t, base, "eve@test.dev", "passwordpassword", "Eve")

	resp, _ := request(t, "POST", base+"/v1/auth/token", map[string]any{
		"email": "eve@test.dev", "password": "passwordpassword",
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	rc := refreshCookie(resp)
	if rc == nil {
		t.Fatalf("rc = nil, want non-nil")
	}

	// First refresh rotates rc -> rc2.
	resp2, _ := request(t, "POST", base+"/v1/auth/refresh", nil, rc)
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("resp2.StatusCode = %v, want %v", resp2.StatusCode, http.StatusOK)
	}
	rc2 := refreshCookie(resp2)
	if rc2 == nil {
		t.Fatalf("rc2 = nil, want non-nil")
	}

	// Replaying the original (now-rotated) rc is reuse -> 401 and chain kill.
	resp3, _ := request(t, "POST", base+"/v1/auth/refresh", nil, rc)
	if resp3.StatusCode != http.StatusUnauthorized {
		t.Fatalf("resp3.StatusCode = %v, want %v", resp3.StatusCode, http.StatusUnauthorized)
	}

	// The legitimate successor rc2 is now revoked as collateral.
	resp4, _ := request(t, "POST", base+"/v1/auth/refresh", nil, rc2)
	if resp4.StatusCode != http.StatusUnauthorized {
		t.Fatalf("resp4.StatusCode = %v, want %v", resp4.StatusCode, http.StatusUnauthorized)
	}
}

// TestRevokeToken logs a token client out: the refresh token stops working.
func TestRevokeToken(t *testing.T) {
	if testing.Short() {
		t.Skip("integration: needs Docker/testcontainers")
	}
	ts := setup(t)
	base := ts.srv.URL
	registerUser(t, base, "mal@test.dev", "passwordpassword", "Mal")

	resp, _ := request(t, "POST", base+"/v1/auth/token", map[string]any{
		"email": "mal@test.dev", "password": "passwordpassword",
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	rc := refreshCookie(resp)
	if rc == nil {
		t.Fatalf("rc = nil, want non-nil")
	}

	resp2, _ := request(t, "POST", base+"/v1/auth/token/revoke", nil, rc)
	if resp2.StatusCode != http.StatusNoContent {
		t.Fatalf("resp2.StatusCode = %v, want %v", resp2.StatusCode, http.StatusNoContent)
	}

	resp3, _ := request(t, "POST", base+"/v1/auth/refresh", nil, rc)
	if resp3.StatusCode != http.StatusUnauthorized {
		t.Fatalf("resp3.StatusCode = %v, want %v", resp3.StatusCode, http.StatusUnauthorized)
	}
}

// TestTokenWrongPassword rejects bad credentials at the token endpoint.
func TestTokenWrongPassword(t *testing.T) {
	if testing.Short() {
		t.Skip("integration: needs Docker/testcontainers")
	}
	ts := setup(t)
	base := ts.srv.URL
	registerUser(t, base, "ada@test.dev", "passwordpassword", "Ada")

	resp, _ := request(t, "POST", base+"/v1/auth/token", map[string]any{
		"email": "ada@test.dev", "password": "wrongwrongwrong",
	}, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusUnauthorized)
	}
}
