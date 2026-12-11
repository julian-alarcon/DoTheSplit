package server_test

import (
	"context"
	"crypto/sha256"
	"net/http"
	"testing"
)

// pinChangeEmailCode rewrites the newest active change_email token so the test
// can submit a known code (see pinVerificationCode).
func pinChangeEmailCode(t *testing.T, ts *testStack, known string) {
	t.Helper()
	sum := sha256.Sum256([]byte(known))
	n, err := ts.raw().PinLatestCodeHash(context.Background(), "change_email", sum[:])
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if n != int64(1) {
		t.Fatalf("expected exactly one pending change_email token: n = %v, want %v", n, int64(1))
	}
}

// loginWithRefresh exchanges credentials and returns both the bearer carrier
// and the dts_refresh cookie, so tests can assert on chain revocation.
func loginWithRefresh(t *testing.T, base, email, pw string) (*http.Cookie, *http.Cookie) {
	t.Helper()
	resp, out := request(t, "POST", base+"/v1/auth/token", map[string]any{
		"email": email, "password": pw,
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusOK)
	}
	rc := refreshCookie(resp)
	if rc == nil {
		t.Fatalf("rc = nil, want non-nil")
	}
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
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusAccepted)
	}
	bodies, err := ts.raw().OutboxBodies(ctx, "verify_change_email")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(bodies) != 1 {
		t.Fatalf("the code goes to the new address: len(bodies) = %d, want %d", len(bodies), 1)
	}

	pinChangeEmailCode(t, ts, "424242")
	resp, out = request(t, "POST", base+"/v1/me/email/change-confirm", map[string]any{
		"code": "424242",
	}, bearer)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusOK)
	}
	if out["email"] != "alice.new@test.dev" {
		t.Fatalf(`out["email"] = %v, want %v`, out["email"], "alice.new@test.dev")
	}
	newRefresh := refreshCookie(resp)
	if newRefresh == nil {
		t.Fatalf("confirm must rotate the refresh cookie: newRefresh = nil, want non-nil")
	}
	if newRefresh.Value == oldRefresh.Value {
		t.Fatalf("newRefresh.Value = %q, want anything else", newRefresh.Value)
	}

	// The freshly minted chain survives and pre-change chains are revoked.
	// Order matters: presenting a revoked token is reuse detection, which
	// kills every chain for the user, so check the new cookie first.
	resp, _ = request(t, "POST", base+"/v1/auth/refresh", nil, newRefresh)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("the rotated cookie keeps this browser logged in: resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	resp, _ = request(t, "POST", base+"/v1/auth/refresh", nil, oldRefresh)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("old refresh chain must be revoked: resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusUnauthorized)
	}

	resp, _ = request(t, "POST", base+"/v1/auth/token", map[string]any{
		"email": "alice@test.dev", "password": "passwordpassword",
	}, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("old email must no longer log in: resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusUnauthorized)
	}
	tokenLogin(t, base, "alice.new@test.dev", "passwordpassword")

	// The code is single-use.
	resp, _ = request(t, "POST", base+"/v1/me/email/change-confirm", map[string]any{
		"code": "424242",
	}, bearer)
	if resp.StatusCode != http.StatusGone {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusGone)
	}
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
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusUnauthorized)
	}
	if out["code"] != "invalid_credentials" {
		t.Fatalf(`out["code"] = %v, want %v`, out["code"], "invalid_credentials")
	}

	resp, out = request(t, "POST", base+"/v1/me/email/change-request", map[string]any{
		"new_email": "admin@test.dev", "password": "passwordpassword",
	}, alice)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusConflict)
	}
	if out["code"] != "email_taken" {
		t.Fatalf(`out["code"] = %v, want %v`, out["code"], "email_taken")
	}

	resp, _ = request(t, "POST", base+"/v1/me/email/change-request", map[string]any{
		"new_email": "alice.new@test.dev", "password": "passwordpassword",
	}, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusUnauthorized)
	}

	n, err := ts.raw().CountVerificationTokens(context.Background(), "change_email", "", false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if n != 0 {
		t.Fatalf("rejected requests must not create change_email tokens: n = %v, want empty", n)
	}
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
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusAccepted)
	}
	pinChangeEmailCode(t, ts, "111111")

	resp, out := request(t, "POST", base+"/v1/me/email/change-confirm", map[string]any{
		"code": "999999",
	}, alice)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusBadRequest)
	}
	if out["code"] != "invalid_code" {
		t.Fatalf(`out["code"] = %v, want %v`, out["code"], "invalid_code")
	}

	if err := ts.raw().ExpireActiveTokens(context.Background(), "change_email"); err != nil {
		t.Fatalf("ts.raw(...).ExpireActiveTokens: %v", err)
	}
	resp, out = request(t, "POST", base+"/v1/me/email/change-confirm", map[string]any{
		"code": "111111",
	}, alice)
	if resp.StatusCode != http.StatusGone {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusGone)
	}
	if out["code"] != "code_expired" {
		t.Fatalf(`out["code"] = %v, want %v`, out["code"], "code_expired")
	}

	resp, me := request(t, "GET", base+"/v1/me", nil, alice)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	if me["email"] != "alice@test.dev" {
		t.Fatalf(`me["email"] = %v, want %v`, me["email"], "alice@test.dev")
	}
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
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusAccepted)
	}
	pinChangeEmailCode(t, ts, "121212")

	resp, _ = request(t, "POST", base+"/v1/me/email/change-request", map[string]any{
		"new_email": "shared@test.dev", "password": "passwordpassword",
	}, bob)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusAccepted)
	}
	pinChangeEmailCode(t, ts, "343434")

	resp, _ = request(t, "POST", base+"/v1/me/email/change-confirm", map[string]any{"code": "343434"}, bob)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}

	resp, out := request(t, "POST", base+"/v1/me/email/change-confirm", map[string]any{"code": "121212"}, alice)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusConflict)
	}
	if out["code"] != "email_taken" {
		t.Fatalf(`out["code"] = %v, want %v`, out["code"], "email_taken")
	}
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
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusCreated)
	}
	danID := out["user"].(map[string]any)["id"].(string)
	pinVerificationCode(t, ts, "555555")

	resp, _ = request(t, "POST", base+"/v1/auth/verify/resend", map[string]any{"email": "dan@test.dev"}, nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusNoContent)
	}

	active, err := ts.raw().CountVerificationTokens(ctx, "register", danID, true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if active != 1 {
		t.Fatalf("resend must leave exactly one active code: active = %v, want %v", active, 1)
	}
	bodies, err := ts.raw().OutboxBodies(ctx, "verify_register")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(bodies) != 2 {
		t.Fatalf("register + resend: len(bodies) = %d, want %d", len(bodies), 2)
	}

	// The pre-resend code is dead.
	resp, _ = request(t, "POST", base+"/v1/auth/verify", map[string]any{
		"email": "dan@test.dev", "code": "555555",
	}, nil)
	if resp.StatusCode == http.StatusOK {
		t.Fatalf("old code must not verify after a resend: resp.StatusCode = %v, want anything else", resp.StatusCode)
	}

	// The new code works.
	pinVerificationCode(t, ts, "666666")
	resp, _ = request(t, "POST", base+"/v1/auth/verify", map[string]any{
		"email": "dan@test.dev", "code": "666666",
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}

	// Unknown and already-verified emails: same 204, nothing enqueued.
	for _, email := range []string{"ghost@test.dev", "dan@test.dev", "admin@test.dev"} {
		resp, _ = request(t, "POST", base+"/v1/auth/verify/resend", map[string]any{"email": email}, nil)
		if resp.StatusCode != http.StatusNoContent {
			t.Fatalf("%s: resp.StatusCode = %v, want %v", email, resp.StatusCode, http.StatusNoContent)
		}
	}
	bodies, err = ts.raw().OutboxBodies(ctx, "verify_register")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(bodies) != 2 {
		t.Fatalf("no-op resends must not enqueue mail: len(bodies) = %d, want %d", len(bodies), 2)
	}
}
