package server_test

import (
	"context"
	"crypto/sha256"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

// pinChangeEmailCode rewrites the newest active change_email token so the test
// can submit a known code (see pinVerificationCode).
func pinChangeEmailCode(t *testing.T, ts *testStack, known string) {
	t.Helper()
	sum := sha256.Sum256([]byte(known))
	n, err := ts.raw().PinLatestCodeHash(context.Background(), "change_email", sum[:])
	require.NoError(t, err)
	require.Equal(t, int64(1), n, "expected exactly one pending change_email token")
}

// loginWithRefresh exchanges credentials and returns both the bearer carrier
// and the dts_refresh cookie, so tests can assert on chain revocation.
func loginWithRefresh(t *testing.T, base, email, pw string) (*http.Cookie, *http.Cookie) {
	t.Helper()
	resp, out := request(t, "POST", base+"/v1/auth/token", map[string]any{
		"email": email, "password": pw,
	}, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, out)
	rc := refreshCookie(resp)
	require.NotNil(t, rc)
	return bearerCred(out["access_token"].(string)), rc
}

// TestEmailChangeHappyPath covers request + confirm: the email swaps, the old
// refresh chain is revoked, the cookie rotates, and only the new email logs in.
func TestEmailChangeHappyPath(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL
	ctx := context.Background()

	registerUser(t, base, "admin@test.dev", "passwordpassword", "Admin")
	registerUser(t, base, "alice@test.dev", "passwordpassword", "Alice")
	configureSMTP(t, ts)
	bearer, oldRefresh := loginWithRefresh(t, base, "alice@test.dev", "passwordpassword")

	resp, out := request(t, "POST", base+"/v1/me/email/change-request", map[string]any{
		"new_email": "alice.new@test.dev", "password": "passwordpassword",
	}, bearer)
	require.Equal(t, http.StatusAccepted, resp.StatusCode, out)
	bodies, err := ts.raw().OutboxBodies(ctx, "verify_change_email")
	require.NoError(t, err)
	require.Len(t, bodies, 1, "the code goes to the new address")

	pinChangeEmailCode(t, ts, "424242")
	resp, out = request(t, "POST", base+"/v1/me/email/change-confirm", map[string]any{
		"code": "424242",
	}, bearer)
	require.Equal(t, http.StatusOK, resp.StatusCode, out)
	require.Equal(t, "alice.new@test.dev", out["email"])
	newRefresh := refreshCookie(resp)
	require.NotNil(t, newRefresh, "confirm must rotate the refresh cookie")
	require.NotEqual(t, oldRefresh.Value, newRefresh.Value)

	// The freshly minted chain survives and pre-change chains are revoked.
	// Order matters: presenting a revoked token is reuse detection, which
	// kills every chain for the user, so check the new cookie first.
	resp, _ = request(t, "POST", base+"/v1/auth/refresh", nil, newRefresh)
	require.Equal(t, http.StatusOK, resp.StatusCode, "the rotated cookie keeps this browser logged in")
	resp, _ = request(t, "POST", base+"/v1/auth/refresh", nil, oldRefresh)
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode, "old refresh chain must be revoked")

	resp, _ = request(t, "POST", base+"/v1/auth/token", map[string]any{
		"email": "alice@test.dev", "password": "passwordpassword",
	}, nil)
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode, "old email must no longer log in")
	tokenLogin(t, base, "alice.new@test.dev", "passwordpassword")

	// The code is single-use.
	resp, _ = request(t, "POST", base+"/v1/me/email/change-confirm", map[string]any{
		"code": "424242",
	}, bearer)
	require.Equal(t, http.StatusGone, resp.StatusCode)
}

// TestEmailChangeRequestErrors pins the request-side rejections; none of them
// may mint a token.
func TestEmailChangeRequestErrors(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL

	registerUser(t, base, "admin@test.dev", "passwordpassword", "Admin")
	_, alice := registerUser(t, base, "alice@test.dev", "passwordpassword", "Alice")
	configureSMTP(t, ts)

	resp, out := request(t, "POST", base+"/v1/me/email/change-request", map[string]any{
		"new_email": "alice.new@test.dev", "password": "WRONG",
	}, alice)
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode, out)
	require.Equal(t, "invalid_credentials", out["code"])

	resp, out = request(t, "POST", base+"/v1/me/email/change-request", map[string]any{
		"new_email": "admin@test.dev", "password": "passwordpassword",
	}, alice)
	require.Equal(t, http.StatusConflict, resp.StatusCode, out)
	require.Equal(t, "email_taken", out["code"])

	resp, _ = request(t, "POST", base+"/v1/me/email/change-request", map[string]any{
		"new_email": "alice.new@test.dev", "password": "passwordpassword",
	}, nil)
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)

	n, err := ts.raw().CountVerificationTokens(context.Background(), "change_email", "", false)
	require.NoError(t, err)
	require.Zero(t, n, "rejected requests must not create change_email tokens")
}

// TestEmailChangeConfirmErrors pins wrong code (400), expired code (410) and
// that a failed confirm leaves the original email in place.
func TestEmailChangeConfirmErrors(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL

	registerUser(t, base, "admin@test.dev", "passwordpassword", "Admin")
	_, alice := registerUser(t, base, "alice@test.dev", "passwordpassword", "Alice")
	configureSMTP(t, ts)

	resp, _ := request(t, "POST", base+"/v1/me/email/change-request", map[string]any{
		"new_email": "alice.new@test.dev", "password": "passwordpassword",
	}, alice)
	require.Equal(t, http.StatusAccepted, resp.StatusCode)
	pinChangeEmailCode(t, ts, "111111")

	resp, out := request(t, "POST", base+"/v1/me/email/change-confirm", map[string]any{
		"code": "999999",
	}, alice)
	require.Equal(t, http.StatusBadRequest, resp.StatusCode, out)
	require.Equal(t, "invalid_code", out["code"])

	require.NoError(t, ts.raw().ExpireActiveTokens(context.Background(), "change_email"))
	resp, out = request(t, "POST", base+"/v1/me/email/change-confirm", map[string]any{
		"code": "111111",
	}, alice)
	require.Equal(t, http.StatusGone, resp.StatusCode, out)
	require.Equal(t, "code_expired", out["code"])

	resp, me := request(t, "GET", base+"/v1/me", nil, alice)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, "alice@test.dev", me["email"])
	tokenLogin(t, base, "alice@test.dev", "passwordpassword")
}

// TestEmailChangeConfirmRace covers the address being claimed between request
// and confirm: the partial unique index surfaces as 409 email_taken.
func TestEmailChangeConfirmRace(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL

	registerUser(t, base, "admin@test.dev", "passwordpassword", "Admin")
	_, alice := registerUser(t, base, "alice@test.dev", "passwordpassword", "Alice")
	_, bob := registerUser(t, base, "bob@test.dev", "passwordpassword", "Bob")
	configureSMTP(t, ts)

	resp, _ := request(t, "POST", base+"/v1/me/email/change-request", map[string]any{
		"new_email": "shared@test.dev", "password": "passwordpassword",
	}, alice)
	require.Equal(t, http.StatusAccepted, resp.StatusCode)
	pinChangeEmailCode(t, ts, "121212")

	resp, _ = request(t, "POST", base+"/v1/me/email/change-request", map[string]any{
		"new_email": "shared@test.dev", "password": "passwordpassword",
	}, bob)
	require.Equal(t, http.StatusAccepted, resp.StatusCode)
	pinChangeEmailCode(t, ts, "343434")

	resp, _ = request(t, "POST", base+"/v1/me/email/change-confirm", map[string]any{"code": "343434"}, bob)
	require.Equal(t, http.StatusOK, resp.StatusCode)

	resp, out := request(t, "POST", base+"/v1/me/email/change-confirm", map[string]any{"code": "121212"}, alice)
	require.Equal(t, http.StatusConflict, resp.StatusCode, out)
	require.Equal(t, "email_taken", out["code"])
}

// TestResendVerification pins that a resend invalidates the previous code and
// mails a new one, and that unknown or already-verified emails get the same
// 204 without any side effect (enumeration-safe).
func TestResendVerification(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL
	ctx := context.Background()

	registerUser(t, base, "admin@test.dev", "passwordpassword", "Admin")
	configureSMTP(t, ts)
	resp, out := request(t, "POST", base+"/v1/auth/register", map[string]any{
		"email": "dan@test.dev", "password": "passwordpassword", "display_name": "Dan",
	}, nil)
	require.Equal(t, http.StatusCreated, resp.StatusCode, out)
	danID := out["user"].(map[string]any)["id"].(string)
	pinVerificationCode(t, ts, "555555")

	resp, _ = request(t, "POST", base+"/v1/auth/verify/resend", map[string]any{"email": "dan@test.dev"}, nil)
	require.Equal(t, http.StatusNoContent, resp.StatusCode)

	active, err := ts.raw().CountVerificationTokens(ctx, "register", danID, true)
	require.NoError(t, err)
	require.Equal(t, 1, active, "resend must leave exactly one active code")
	bodies, err := ts.raw().OutboxBodies(ctx, "verify_register")
	require.NoError(t, err)
	require.Len(t, bodies, 2, "register + resend")

	// The pre-resend code is dead.
	resp, _ = request(t, "POST", base+"/v1/auth/verify", map[string]any{
		"email": "dan@test.dev", "code": "555555",
	}, nil)
	require.NotEqual(t, http.StatusOK, resp.StatusCode, "old code must not verify after a resend")

	// The new code works.
	pinVerificationCode(t, ts, "666666")
	resp, _ = request(t, "POST", base+"/v1/auth/verify", map[string]any{
		"email": "dan@test.dev", "code": "666666",
	}, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode)

	// Unknown and already-verified emails: same 204, nothing enqueued.
	for _, email := range []string{"ghost@test.dev", "dan@test.dev", "admin@test.dev"} {
		resp, _ = request(t, "POST", base+"/v1/auth/verify/resend", map[string]any{"email": email}, nil)
		require.Equal(t, http.StatusNoContent, resp.StatusCode, email)
	}
	bodies, err = ts.raw().OutboxBodies(ctx, "verify_register")
	require.NoError(t, err)
	require.Len(t, bodies, 2, "no-op resends must not enqueue mail")
}
