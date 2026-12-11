package server_test

import (
	"context"
	"crypto/sha256"
	"net/http"
	"testing"
)

// configureSMTP writes a single smtp_config row so the API treats the
// instance as SMTP-configured. Real connectivity isn't needed - only the
// API path that *enqueues* (and triggers the verification flow) is
// exercised here.
func configureSMTP(t *testing.T, ts *testStack) {
	t.Helper()
	if err := ts.raw().SeedSMTPConfig(context.Background()); err != nil {
		t.Fatalf("ts.raw().SeedSMTPConfig(context.Background()): %v", err)
	}
}

// pinVerificationCode overwrites the most recent unconsumed register-purpose
// token's code_hash to SHA-256(known) so the test can submit `known`. We
// can't recover the cleartext from the row (it's hashed) and the email body
// is plain text in the outbox - this is the simplest equivalent.
func pinVerificationCode(t *testing.T, ts *testStack, known string) {
	t.Helper()
	sum := sha256.Sum256([]byte(known))
	n, err := ts.raw().PinLatestCodeHash(context.Background(), "register", sum[:])
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if n != int64(1) {
		t.Fatalf("expected exactly one pending register token: n = %v, want %v", n, int64(1))
	}
}

// pinPasswordResetCode is the password_reset analogue of
// pinVerificationCode: rewrites the most recent active password_reset
// token's code_hash so the test can submit a known code.
func pinPasswordResetCode(t *testing.T, ts *testStack, known string) {
	t.Helper()
	sum := sha256.Sum256([]byte(known))
	n, err := ts.raw().PinLatestCodeHash(context.Background(), "password_reset", sum[:])
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if n != int64(1) {
		t.Fatalf("expected exactly one pending password_reset token: n = %v, want %v", n, int64(1))
	}
}

// TestEmailVerificationFlow covers the SMTP-configured registration path.
func TestEmailVerificationFlow(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL

	// Bootstrap admin first via the install ceremony (no SMTP yet → auto-verified).
	registerUser(t, base, "admin@test.dev", "passwordpassword", "Admin")

	// Configure SMTP so subsequent registrations enter the verify path.
	configureSMTP(t, ts)

	body := map[string]any{
		"email":        "alice@test.dev",
		"password":     "passwordpassword",
		"display_name": "Alice",
	}
	resp, out := request(t, "POST", base+"/v1/auth/register", body, nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusCreated)
	}
	vreq, ok := out["verification_required"].(bool)
	if !ok {
		t.Fatalf("missing verification_required: %v: ok = false, want true", out)
	}
	if !vreq {
		t.Fatalf("vreq = false, want true")
	}

	// Token login is refused with 403 + email_unverified.
	resp, errBody := request(t, "POST", base+"/v1/auth/token", map[string]any{
		"email":    "alice@test.dev",
		"password": "passwordpassword",
	}, nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusForbidden)
	}
	if errBody["code"] != "email_unverified" {
		t.Fatalf(`errBody["code"] = %v, want %v`, errBody["code"], "email_unverified")
	}

	// Pin the code and submit it.
	knownCode := "123456"
	pinVerificationCode(t, ts, knownCode)

	resp, _ = request(t, "POST", base+"/v1/auth/verify", map[string]any{
		"email": "alice@test.dev",
		"code":  knownCode,
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}

	// Token login now succeeds.
	resp, _ = request(t, "POST", base+"/v1/auth/token", map[string]any{
		"email":    "alice@test.dev",
		"password": "passwordpassword",
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
}

// TestEmailVerificationWrongCode confirms a bad code returns 400, then that
// the attempts counter blocks further submissions after 5 misses.
func TestEmailVerificationWrongCode(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL

	registerUser(t, base, "admin@test.dev", "passwordpassword", "Admin")
	configureSMTP(t, ts)
	_, _ = request(t, "POST", base+"/v1/auth/register", map[string]any{
		"email":        "bob@test.dev",
		"password":     "passwordpassword",
		"display_name": "Bob",
	}, nil)

	for range 5 {
		resp, _ := request(t, "POST", base+"/v1/auth/verify", map[string]any{
			"email": "bob@test.dev",
			"code":  "000000",
		}, nil)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusBadRequest)
		}
	}
	// 6th attempt should be rate-limited.
	resp, _ := request(t, "POST", base+"/v1/auth/verify", map[string]any{
		"email": "bob@test.dev",
		"code":  "000000",
	}, nil)
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusTooManyRequests)
	}
}

// TestNotificationPrefsRoundTrip writes prefs through the API and reads them
// back. Defaults are off; PATCH replaces the blob.
func TestNotificationPrefsRoundTrip(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL
	_, cookie := registerUser(t, base, "carol@test.dev", "passwordpassword", "Carol")

	// Initial GET - all flags off (absent or false).
	resp, out := request(t, "GET", base+"/v1/me/notifications", nil, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	if v, ok := out["notify_settlement"].(bool); ok {
		if v {
			t.Fatalf("v = true, want false")
		}
	}

	// PATCH - turn settlement on.
	resp, _ = request(t, "PATCH", base+"/v1/me/notifications", map[string]any{
		"notify_settlement": true,
	}, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}

	// Read back.
	resp, out = request(t, "GET", base+"/v1/me/notifications", nil, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	v, ok := out["notify_settlement"].(bool)
	if !ok {
		t.Fatalf("missing notify_settlement: %v: ok = false, want true", out)
	}
	if !v {
		t.Fatalf("v = false, want true")
	}
	if v2, ok2 := out["notify_recurring_run"].(bool); ok2 {
		if v2 {
			t.Fatalf("v2 = true, want false")
		}
	}
}

// TestRegisterAutoVerifiesWithoutSMTP confirms the bootstrap-friendly
// fallback: with no smtp_config row, registration auto-verifies the account so
// token login works immediately (no verify step).
func TestRegisterAutoVerifiesWithoutSMTP(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL
	// First registration goes through the install ceremony.
	_, cred := registerUser(t, base, "first@test.dev", "passwordpassword", "First")
	if cred == nil {
		t.Fatalf("cred = nil, want non-nil")
	}

	// Second registration still has no SMTP configured → 201,
	// verification_required=false, token login works without a verify step.
	body := map[string]any{
		"email":        "second@test.dev",
		"password":     "passwordpassword",
		"display_name": "Second",
	}
	resp, out := request(t, "POST", base+"/v1/auth/register", body, nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusCreated)
	}
	if v, ok := out["verification_required"].(bool); ok {
		if v {
			t.Fatalf("v = true, want false")
		}
	}

	resp, _ = request(t, "POST", base+"/v1/auth/token", map[string]any{
		"email":    "second@test.dev",
		"password": "passwordpassword",
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
}

// TestPasswordResetHappyPath covers the full forgot-password flow:
// register a user (auto-verified, no SMTP yet) → configure SMTP →
// request reset → pin known code → confirm with new password → log in
// with the new password.
func TestPasswordResetHappyPath(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL

	registerUser(t, base, "admin@test.dev", "passwordpassword", "Admin")
	registerUser(t, base, "alice@test.dev", "passwordpassword", "Alice")
	configureSMTP(t, ts)

	resp, _ := request(t, "POST", base+"/v1/auth/password-reset/request", map[string]any{
		"email": "alice@test.dev",
	}, nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusNoContent)
	}

	knownCode := "654321"
	pinPasswordResetCode(t, ts, knownCode)

	resp, _ = request(t, "POST", base+"/v1/auth/password-reset/confirm", map[string]any{
		"email":        "alice@test.dev",
		"code":         knownCode,
		"new_password": "newpasswordnewpassword",
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}

	// Old password no longer works.
	resp, _ = request(t, "POST", base+"/v1/auth/token", map[string]any{
		"email":    "alice@test.dev",
		"password": "passwordpassword",
	}, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusUnauthorized)
	}

	// New password works.
	resp, _ = request(t, "POST", base+"/v1/auth/token", map[string]any{
		"email":    "alice@test.dev",
		"password": "newpasswordnewpassword",
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
}

// TestPasswordResetWrongCode confirms 5 wrong attempts each return 400 and
// the 6th flips to 429 (token attempts >= verifyMaxAttempts).
func TestPasswordResetWrongCode(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL

	registerUser(t, base, "admin@test.dev", "passwordpassword", "Admin")
	registerUser(t, base, "bob@test.dev", "passwordpassword", "Bob")
	configureSMTP(t, ts)

	resp, _ := request(t, "POST", base+"/v1/auth/password-reset/request", map[string]any{
		"email": "bob@test.dev",
	}, nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusNoContent)
	}

	for range 5 {
		resp, _ := request(t, "POST", base+"/v1/auth/password-reset/confirm", map[string]any{
			"email":        "bob@test.dev",
			"code":         "000000",
			"new_password": "newpasswordnewpassword",
		}, nil)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusBadRequest)
		}
	}
	// 6th attempt should be rate-limited.
	resp, _ = request(t, "POST", base+"/v1/auth/password-reset/confirm", map[string]any{
		"email":        "bob@test.dev",
		"code":         "000000",
		"new_password": "newpasswordnewpassword",
	}, nil)
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusTooManyRequests)
	}
}

// TestPasswordResetExpired forces the token's expires_at into the past and
// expects 410 Gone on confirm.
func TestPasswordResetExpired(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL

	registerUser(t, base, "admin@test.dev", "passwordpassword", "Admin")
	registerUser(t, base, "carol@test.dev", "passwordpassword", "Carol")
	configureSMTP(t, ts)

	resp, _ := request(t, "POST", base+"/v1/auth/password-reset/request", map[string]any{
		"email": "carol@test.dev",
	}, nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusNoContent)
	}

	knownCode := "999999"
	pinPasswordResetCode(t, ts, knownCode)
	// Force-expire the token.
	if err := ts.raw().ExpireActiveTokens(context.Background(), "password_reset"); err != nil {
		t.Fatalf("ts.raw(...).ExpireActiveTokens: %v", err)
	}

	resp, _ = request(t, "POST", base+"/v1/auth/password-reset/confirm", map[string]any{
		"email":        "carol@test.dev",
		"code":         knownCode,
		"new_password": "newpasswordnewpassword",
	}, nil)
	if resp.StatusCode != http.StatusGone {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusGone)
	}
}

// TestPasswordResetEnumerationSafe asserts that requesting reset for an
// unknown email still returns 204 and never creates a token row.
func TestPasswordResetEnumerationSafe(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL

	registerUser(t, base, "admin@test.dev", "passwordpassword", "Admin")
	configureSMTP(t, ts)

	resp, _ := request(t, "POST", base+"/v1/auth/password-reset/request", map[string]any{
		"email": "ghost@test.dev",
	}, nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusNoContent)
	}

	n, err := ts.raw().CountVerificationTokens(context.Background(), "password_reset", "", false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if n != 0 {
		t.Fatalf("no password_reset token should be created for an unknown email: n = %v, want %v", n, 0)
	}
}
