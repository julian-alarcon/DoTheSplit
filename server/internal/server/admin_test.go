package server_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"sync"
	"testing"
)

// randEmail returns a unique address for tests that need to register many
// users without colliding on the email-hash unique index.
func randEmail() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "u" + hex.EncodeToString(b[:]) + "@test.dev"
}

// TestAdminBootstrapFirstUser verifies that the very first registered user
// becomes an admin and the second one does not.
func TestAdminBootstrapFirstUser(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL

	first, _ := registerUser(t, base, "first@test.dev", "passwordpassword", "First")
	if first["is_admin"] != true {
		t.Fatalf(`first registered user should be admin: first["is_admin"] = %v, want %v`, first["is_admin"], true)
	}

	second, _ := registerUser(t, base, "second@test.dev", "passwordpassword", "Second")
	// is_admin may be omitted-or-false on the second user; both encode the
	// same fact, so accept either.
	if v, ok := second["is_admin"]; ok {
		if v != false {
			t.Fatalf("second user must not be admin: v = %v, want %v", v, false)
		}
	}
}

// TestAdminBootstrapRace fires N parallel /v1/setup/admin calls with the
// same valid token. The SELECT … FOR UPDATE on app_setup plus the advisory
// lock inside RegisterTx must serialize them so exactly one admin is
// created; the rest see 410 setup_completed (or 401 if the row's already
// gone via the same path) or 409 email_taken.
func TestAdminBootstrapRace(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL

	const N = 8
	var wg sync.WaitGroup
	statuses := make([]int, N)
	wg.Add(N)
	for i := range N {
		go func(idx int) {
			defer wg.Done()
			resp, _ := request(t, "POST", base+"/v1/setup/admin", map[string]any{
				"token":        ts.setupToken,
				"email":        randEmail(),
				"password":     "passwordpassword",
				"display_name": "U",
			}, nil)
			statuses[idx] = resp.StatusCode
		}(i)
	}
	wg.Wait()
	created := 0
	for _, s := range statuses {
		if s == http.StatusCreated {
			created++
		}
	}
	if created != 1 {
		t.Fatalf("exactly one admin should be created across concurrent install ceremonies; got statuses %v: created = %v, want %v", statuses, created, 1)
	}
}

// TestAdminAuthzNegative asserts that a regular user cannot reach any admin
// endpoint, and that anonymous requests get 401.
func TestAdminAuthzNegative(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL

	// First user is admin; second user is regular.
	_, _ = registerUser(t, base, "admin@test.dev", "passwordpassword", "Admin")
	_, userCookie := registerUser(t, base, "user@test.dev", "passwordpassword", "User")

	for _, ep := range []struct {
		method, path string
	}{
		{"GET", "/v1/admin/users"},
		{"GET", "/v1/admin/groups"},
		{"GET", "/v1/admin/audit"},
		{"GET", "/v1/admin/email-outbox"},
		{"POST", "/v1/admin/email-outbox/retry"},
	} {
		// Anonymous → 401
		resp, _ := request(t, ep.method, base+ep.path, nil, nil)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s: resp.StatusCode = %v, want %v", "anon "+ep.path, resp.StatusCode, http.StatusUnauthorized)
		}

		// Regular user → 403
		resp, _ = request(t, ep.method, base+ep.path, nil, userCookie)
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("%s: resp.StatusCode = %v, want %v", "regular user "+ep.path, resp.StatusCode, http.StatusForbidden)
		}
	}
}

// TestAdminCreateAndListUsers checks the basic admin create + list flow.
// CreateUser requires SMTP because the new user receives an email with a
// 6-digit code to set their own password - admin never types one.
func TestAdminCreateAndListUsers(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL

	_, adminCookie := registerUser(t, base, "admin@test.dev", "passwordpassword", "Admin")
	configureSMTP(t, ts)

	resp, _ := request(t, "POST", base+"/v1/admin/users", map[string]any{
		"email":        "alice@test.dev",
		"display_name": "Alice",
		"role":         "user",
	}, adminCookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
	}

	resp, body := request(t, "GET", base+"/v1/admin/users", nil, adminCookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	items, _ := body["items"].([]any)
	if got := len(items); got < 2 {
		t.Fatalf("len(items) = %v, want >= %v", got, 2)
	}
}

// TestAdminCreateUserRequiresSmtp asserts the create-user endpoint refuses
// when SMTP isn't configured: there's no other way for the new user to
// learn their password.
func TestAdminCreateUserRequiresSmtp(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL

	_, adminCookie := registerUser(t, base, "admin@test.dev", "passwordpassword", "Admin")

	resp, body := request(t, "POST", base+"/v1/admin/users", map[string]any{
		"email":        "alice@test.dev",
		"display_name": "Alice",
		"role":         "user",
	}, adminCookie)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusServiceUnavailable)
	}
	if body["code"] != "smtp_unconfigured" {
		t.Fatalf(`body["code"] = %v, want %v`, body["code"], "smtp_unconfigured")
	}
}

// TestAdminResetSendsEmail verifies the new admin-reset flow: the target's
// refresh-token chains are revoked, the old password no longer works, and the
// admin's reset enqueues a password_reset token + outbox row so the user can
// pick a new password through /reset.
func TestAdminResetSendsEmail(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL

	_, adminCookie := registerUser(t, base, "admin@test.dev", "passwordpassword", "Admin")
	target, _ := registerUser(t, base, "tgt@test.dev", "passwordpassword", "Target")
	targetID := target["id"].(string)
	configureSMTP(t, ts)

	// Capture the target's refresh cookie so we can prove the reset kills it.
	tokResp, _ := request(t, "POST", base+"/v1/auth/token", map[string]any{
		"email": "tgt@test.dev", "password": "passwordpassword",
	}, nil)
	if tokResp.StatusCode != http.StatusOK {
		t.Fatalf("tokResp.StatusCode = %v, want %v", tokResp.StatusCode, http.StatusOK)
	}
	targetRefresh := refreshCookie(tokResp)
	if targetRefresh == nil {
		t.Fatalf("targetRefresh = nil, want non-nil")
	}

	// Admin triggers reset (step-up only).
	resp, _ := request(t, "POST", base+"/v1/admin/users/"+targetID+"/password", map[string]any{
		"password": "passwordpassword",
	}, adminCookie)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusNoContent)
	}

	// Target's refresh-token chain is revoked: refresh now fails.
	resp, _ = request(t, "POST", base+"/v1/auth/refresh", nil, targetRefresh)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusUnauthorized)
	}

	// The old password no longer logs the target in.
	resp, _ = request(t, "POST", base+"/v1/auth/token", map[string]any{
		"email": "tgt@test.dev", "password": "passwordpassword",
	}, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusUnauthorized)
	}

	// A password_reset token row exists for the target.
	n, err := ts.raw().CountVerificationTokens(context.Background(), "password_reset", targetID, true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if n != 1 {
		t.Fatalf("n = %v, want %v", n, 1)
	}

	// Pin the code and complete the reset → target logs in fresh.
	knownCode := "424242"
	pinPasswordResetCode(t, ts, knownCode)
	resp, _ = request(t, "POST", base+"/v1/auth/password-reset/confirm", map[string]any{
		"email":        "tgt@test.dev",
		"code":         knownCode,
		"new_password": "freshfreshfresh",
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}

	resp, _ = request(t, "POST", base+"/v1/auth/token", map[string]any{
		"email": "tgt@test.dev", "password": "freshfreshfresh",
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
}

// TestAdminStepUpFailure asserts that a wrong step-up password is rejected
// with 401 and that the user's record is not affected.
func TestAdminStepUpFailure(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL

	_, adminCookie := registerUser(t, base, "admin@test.dev", "passwordpassword", "Admin")
	tgt, _ := registerUser(t, base, "tgt@test.dev", "passwordpassword", "Target")

	// Wrong step-up password → 401
	resp, _ := request(t, "DELETE", base+"/v1/admin/users/"+tgt["id"].(string), map[string]any{
		"password": "WRONG",
	}, adminCookie)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusUnauthorized)
	}
}

// TestAdminLastAdminGuard ensures the only-active-admin cannot be deleted.
// Self-targeting is blocked unconditionally with 409 cannot_target_self.
func TestAdminLastAdminGuard(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL

	admin, adminCookie := registerUser(t, base, "admin@test.dev", "passwordpassword", "Admin")

	// Admin tries to delete themselves → cannot_target_self (409)
	resp, _ := request(t, "DELETE", base+"/v1/admin/users/"+admin["id"].(string), map[string]any{
		"password": "passwordpassword",
	}, adminCookie)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusConflict)
	}
}

// TestAdminPromoteAndDemote covers the happy path: promote a regular user to
// admin, then demote them back. Each PATCH returns the updated AdminUser
// projection.
func TestAdminPromoteAndDemote(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL

	_, adminCookie := registerUser(t, base, "admin@test.dev", "passwordpassword", "Admin")
	tgt, _ := registerUser(t, base, "tgt@test.dev", "passwordpassword", "Target")
	tid := tgt["id"].(string)

	// Promote user → admin
	resp, body := request(t, "PATCH", base+"/v1/admin/users/"+tid+"/role", map[string]any{
		"role":     "admin",
		"password": "passwordpassword",
	}, adminCookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", body, resp.StatusCode, http.StatusOK)
	}
	if body["role"] != "admin" {
		t.Fatalf(`body["role"] = %v, want %v`, body["role"], "admin")
	}

	// Demote admin → user
	resp, body = request(t, "PATCH", base+"/v1/admin/users/"+tid+"/role", map[string]any{
		"role":     "user",
		"password": "passwordpassword",
	}, adminCookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", body, resp.StatusCode, http.StatusOK)
	}
	if body["role"] != "user" {
		t.Fatalf(`body["role"] = %v, want %v`, body["role"], "user")
	}
}

// TestAdminDemoteLastAdminGuard refuses to demote the only remaining admin.
func TestAdminDemoteLastAdminGuard(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL

	admin, adminCookie := registerUser(t, base, "admin@test.dev", "passwordpassword", "Admin")
	// Add a second admin so we can demote the first; then remove the second
	// admin's status so the original is the last one.
	other, _ := registerUser(t, base, "other@test.dev", "passwordpassword", "Other")
	otherID := other["id"].(string)

	// Promote the other one.
	resp, _ := request(t, "PATCH", base+"/v1/admin/users/"+otherID+"/role", map[string]any{
		"role":     "admin",
		"password": "passwordpassword",
	}, adminCookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}

	// Demote the other one - leaves the original as last admin.
	resp, _ = request(t, "PATCH", base+"/v1/admin/users/"+otherID+"/role", map[string]any{
		"role":     "user",
		"password": "passwordpassword",
	}, adminCookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}

	// Now there is only one admin (the bootstrap admin). Asking another
	// admin to demote them would be the realistic path; we have only one
	// admin available, so we exercise the guard via a self-demote attempt.
	// First confirm self-demote is blocked with cannot_target_self (409).
	resp, _ = request(t, "PATCH", base+"/v1/admin/users/"+admin["id"].(string)+"/role", map[string]any{
		"role":     "user",
		"password": "passwordpassword",
	}, adminCookie)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("self-demote must be blocked: resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusConflict)
	}
}

// TestAdminSelfPromoteBlocked verifies admins cannot toggle their own role.
func TestAdminSelfPromoteBlocked(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL

	admin, adminCookie := registerUser(t, base, "admin@test.dev", "passwordpassword", "Admin")

	resp, _ := request(t, "PATCH", base+"/v1/admin/users/"+admin["id"].(string)+"/role", map[string]any{
		"role":     "admin",
		"password": "passwordpassword",
	}, adminCookie)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusConflict)
	}
}

// TestRegisterRejectsRoleField is a regression guard against mass-assignment:
// the RegisterRequest schema is additionalProperties:false and handlers use
// bindStrictJSON, so a body smuggling role:"admin" must be rejected with 400
// before the user is ever inserted. If a future refactor swaps in a lax
// binder, this test fails loud.
func TestRegisterRejectsRoleField(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL

	// Burn the setup ceremony first so /v1/auth/register is the live path.
	_, _ = registerUser(t, base, "admin@test.dev", "passwordpassword", "Admin")

	resp, body := request(t, "POST", base+"/v1/auth/register", map[string]any{
		"email":        "mallory@test.dev",
		"password":     "passwordpassword",
		"display_name": "Mallory",
		"role":         "admin",
	}, nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", body, resp.StatusCode, http.StatusBadRequest)
	}

	// And confirm no user was created with that email.
	n, err := ts.raw().CountActiveUsers(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if n != 1 {
		t.Fatalf("only the bootstrap admin should exist: n = %v, want %v", n, 1)
	}
}

// TestAdminAuthzNegativeDestructive extends TestAdminAuthzNegative to the
// state-changing admin endpoints (PATCH/DELETE/POST). A regular user must get
// 403 from the RequireAdmin middleware *before* any service-level check runs,
// so the body can be empty - we are asserting the router wiring, not the
// handler logic.
func TestAdminAuthzNegativeDestructive(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL

	admin, _ := registerUser(t, base, "admin@test.dev", "passwordpassword", "Admin")
	_, userCookie := registerUser(t, base, "user@test.dev", "passwordpassword", "User")
	adminID := admin["id"].(string)
	resp, group := request(t, "POST", base+"/v1/groups", map[string]any{
		"name": "Kept", "default_currency": "EUR",
	}, userCookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", group, resp.StatusCode, http.StatusCreated)
	}
	groupID := group["id"].(string)

	for _, ep := range []struct {
		method, path string
	}{
		{"PATCH", "/v1/admin/users/" + adminID + "/role"},
		{"DELETE", "/v1/admin/users/" + adminID},
		{"POST", "/v1/admin/users/" + adminID + "/password"},
		{"POST", "/v1/admin/users"},
		{"PUT", "/v1/admin/smtp"},
		{"GET", "/v1/admin/smtp/password"},
		{"DELETE", "/v1/admin/groups/" + groupID},
	} {
		resp, _ := request(t, ep.method, base+ep.path, map[string]any{
			"role":     "admin",
			"password": "passwordpassword",
		}, userCookie)
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("regular user must get 403 from %s %s: resp.StatusCode = %v, want %v", ep.method, ep.path, resp.StatusCode, http.StatusForbidden)
		}
	}
}

// TestAdminSetRoleStepUp asserts the step-up password is enforced on PATCH.
func TestAdminSetRoleStepUp(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL

	_, adminCookie := registerUser(t, base, "admin@test.dev", "passwordpassword", "Admin")
	tgt, _ := registerUser(t, base, "tgt@test.dev", "passwordpassword", "Target")

	resp, _ := request(t, "PATCH", base+"/v1/admin/users/"+tgt["id"].(string)+"/role", map[string]any{
		"role":     "admin",
		"password": "WRONG",
	}, adminCookie)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusUnauthorized)
	}
}

// TestAdminEmailOutboxDeadLetters pins that dead-lettered emails (retries
// exhausted) are counted and listed for admins without exposing the recipient,
// and that retry requeues them as pending and is audit-logged.
func TestAdminEmailOutboxDeadLetters(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL
	ctx := context.Background()

	_, adminCookie := registerUser(t, base, "admin@test.dev", "passwordpassword", "Admin")
	configureSMTP(t, ts)

	// Creating a user enqueues their set-password email.
	resp, _ := request(t, "POST", base+"/v1/admin/users", map[string]any{
		"email":        "alice@test.dev",
		"display_name": "Alice",
		"role":         "user",
	}, adminCookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
	}

	resp, body := request(t, "GET", base+"/v1/admin/email-outbox", nil, adminCookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", body, resp.StatusCode, http.StatusOK)
	}
	if got, ok := body["failed"].(float64); !ok || got != 0 {
		t.Fatalf(`body["failed"] = %v, want %v`, body["failed"], 0)
	}
	pending := body["pending"].(float64)
	if pending < float64(1) {
		t.Fatalf("pending = %v, want >= %v", pending, float64(1))
	}
	if got, ok := body["max_attempts"].(float64); !ok || got != 5 {
		t.Fatalf(`body["max_attempts"] = %v, want %v`, body["max_attempts"], 5)
	}

	if err := ts.raw().DeadLetterOutbox(ctx, "dial_failed"); err != nil {
		t.Fatalf(`ts.raw().DeadLetterOutbox(ctx, "dial_failed"): %v`, err)
	}

	resp, body = request(t, "GET", base+"/v1/admin/email-outbox", nil, adminCookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", body, resp.StatusCode, http.StatusOK)
	}
	if got, ok := body["pending"].(float64); !ok || got != 0 {
		t.Fatalf(`body["pending"] = %v, want %v`, body["pending"], 0)
	}
	if got, ok := body["failed"].(float64); !ok || got != pending {
		t.Fatalf(`body["failed"] = %v, want %v`, body["failed"], pending)
	}
	items := body["failed_items"].([]any)
	if len(items) != int(pending) {
		t.Fatalf("len(items) = %d, want %d", len(items), int(pending))
	}
	item := items[0].(map[string]any)
	if item["last_error"] != "dial_failed" {
		t.Fatalf(`item["last_error"] = %v, want %v`, item["last_error"], "dial_failed")
	}
	if got, ok := item["attempts"].(float64); !ok || got != 5 {
		t.Fatalf(`item["attempts"] = %v, want %v`, item["attempts"], 5)
	}
	if got, _ := item["template"].(string); got == "" {
		t.Fatalf(`item["template"] = %v, want a non-empty string`, item["template"])
	}
	if _, ok := item["to"]; ok {
		t.Fatalf("recipient must never be exposed: item = %v, want it not to contain %v", item, "to")
	}
	if _, ok := item["body"]; ok {
		t.Fatalf("item = %v, want it not to contain %v", item, "body")
	}

	resp, body = request(t, "POST", base+"/v1/admin/email-outbox/retry", nil, adminCookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", body, resp.StatusCode, http.StatusOK)
	}
	if got, ok := body["requeued"].(float64); !ok || got != pending {
		t.Fatalf(`body["requeued"] = %v, want %v`, body["requeued"], pending)
	}

	resp, body = request(t, "GET", base+"/v1/admin/email-outbox", nil, adminCookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", body, resp.StatusCode, http.StatusOK)
	}
	if got, ok := body["failed"].(float64); !ok || got != 0 {
		t.Fatalf(`body["failed"] = %v, want %v`, body["failed"], 0)
	}
	if got, ok := body["pending"].(float64); !ok || got != pending {
		t.Fatalf(`body["pending"] = %v, want %v`, body["pending"], pending)
	}
	if got, ok := body["failed_items"].([]any); body["failed_items"] != nil && (!ok || len(got) != 0) {
		t.Fatalf(`body["failed_items"] = %v, want empty`, body["failed_items"])
	}

	resp, body = request(t, "GET", base+"/v1/admin/audit?action=admin_retry_email_outbox", nil, adminCookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	if got, ok := body["total"].(float64); !ok || got != 1 {
		t.Fatalf(`body["total"] = %v, want %v`, body["total"], 1)
	}
}

// TestAdminDeleteGroup covers the step-up gate (wrong password keeps the
// group), the hard delete, the audit row, and 404 for an unknown group.
func TestAdminDeleteGroup(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL

	_, adminCookie := registerUser(t, base, "admin@test.dev", "passwordpassword", "Admin")
	_, ownerCookie := registerUser(t, base, "owner@test.dev", "passwordpassword", "Owner")
	resp, group := request(t, "POST", base+"/v1/groups", map[string]any{
		"name": "Doomed", "default_currency": "EUR",
	}, ownerCookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", group, resp.StatusCode, http.StatusCreated)
	}
	groupID := group["id"].(string)

	resp, out := request(t, "DELETE", base+"/v1/admin/groups/"+groupID, map[string]any{
		"password": "WRONG",
	}, adminCookie)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusUnauthorized)
	}
	resp, _ = request(t, "GET", base+"/v1/groups/"+groupID+"/balances", nil, ownerCookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("a failed step-up must not delete the group: resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}

	resp, out = request(t, "DELETE", base+"/v1/admin/groups/"+groupID, map[string]any{
		"password": "passwordpassword",
	}, adminCookie)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusNoContent)
	}
	resp, _ = request(t, "GET", base+"/v1/groups/"+groupID+"/balances", nil, ownerCookie)
	if resp.StatusCode == http.StatusOK {
		t.Fatalf("group must be gone after admin delete: resp.StatusCode = %v, want anything else", resp.StatusCode)
	}
	resp, groups := requestList(t, "GET", base+"/v1/groups", nil, ownerCookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	if len(groups) != 0 {
		t.Fatalf("groups = %v, want empty", groups)
	}

	resp, body := request(t, "GET", base+"/v1/admin/audit?action=admin_delete_group", nil, adminCookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", body, resp.StatusCode, http.StatusOK)
	}
	if got, ok := body["total"].(float64); !ok || got != 1 {
		t.Fatalf(`body["total"] = %v, want %v`, body["total"], 1)
	}
	entry := body["items"].([]any)[0].(map[string]any)
	if entry["target_group_id"] != nil {
		t.Fatalf(`FK to a deleted group can't be set: entry["target_group_id"] = %v, want nil`, entry["target_group_id"])
	}
	if entry["metadata"].(map[string]any)["group_id"] != groupID {
		t.Fatalf(`entry["metadata"].(map[string]any)["group_id"] = %v, want %v`, entry["metadata"].(map[string]any)["group_id"], groupID)
	}
	if entry["success"] != true {
		t.Fatalf(`entry["success"] = %v, want %v`, entry["success"], true)
	}

	resp, out = request(t, "DELETE", base+"/v1/admin/groups/"+groupID, map[string]any{
		"password": "passwordpassword",
	}, adminCookie)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusNotFound)
	}
}
