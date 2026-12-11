package server_test

import (
	"net/http"
	"testing"
)

// TestSetupHappyPath exercises the install ceremony from a fresh DB:
// status reports unlocked, wrong token is rejected, the right token mints
// the first user as admin, status flips to locked, and a re-attempt with
// the same token returns 410 Gone.
func TestSetupHappyPath(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL

	// Pre-setup: status is unlocked.
	resp, body := request(t, "GET", base+"/v1/setup/status", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	if body["locked"] != false {
		t.Fatalf(`body["locked"] = %v, want %v`, body["locked"], false)
	}

	// Wrong token → 401.
	resp, _ = request(t, "POST", base+"/v1/setup/admin", map[string]any{
		"token":        "WRONG",
		"email":        "admin@test.dev",
		"password":     "passwordpassword",
		"display_name": "Admin",
	}, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusUnauthorized)
	}

	// Right token → 201, role=admin.
	resp, body = request(t, "POST", base+"/v1/setup/admin", map[string]any{
		"token":        ts.setupToken,
		"email":        "admin@test.dev",
		"password":     "passwordpassword",
		"display_name": "Admin",
	}, nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", body, resp.StatusCode, http.StatusCreated)
	}
	if body["is_admin"] != true {
		t.Fatalf(`body["is_admin"] = %v, want %v`, body["is_admin"], true)
	}

	// The SPA follows setup with a token login; do the same for a bearer cred.
	cred := tokenLogin(t, base, "admin@test.dev", "passwordpassword")

	// /v1/me confirms the admin role.
	resp, body = request(t, "GET", base+"/v1/me", nil, cred)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	if body["is_admin"] != true {
		t.Fatalf(`body["is_admin"] = %v, want %v`, body["is_admin"], true)
	}

	// Status now locked.
	resp, body = request(t, "GET", base+"/v1/setup/status", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	if body["locked"] != true {
		t.Fatalf(`body["locked"] = %v, want %v`, body["locked"], true)
	}

	// Replaying the ceremony returns 410 even with the original token.
	resp, _ = request(t, "POST", base+"/v1/setup/admin", map[string]any{
		"token":        ts.setupToken,
		"email":        "second@test.dev",
		"password":     "passwordpassword",
		"display_name": "Second",
	}, nil)
	if resp.StatusCode != http.StatusGone {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusGone)
	}
}

// TestRegisterBlockedDuringSetup asserts that /v1/auth/register is closed
// while setup is unlocked, and reopens (with role=user) once consumed.
func TestRegisterBlockedDuringSetup(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL

	// Pre-setup: register is gated.
	resp, body := request(t, "POST", base+"/v1/auth/register", map[string]any{
		"email":        "early@test.dev",
		"password":     "passwordpassword",
		"display_name": "Early",
	}, nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusForbidden)
	}
	if body["code"] != "setup_required" {
		t.Fatalf(`body["code"] = %v, want %v`, body["code"], "setup_required")
	}

	// Consume setup via the proper path.
	resp, _ = request(t, "POST", base+"/v1/setup/admin", map[string]any{
		"token":        ts.setupToken,
		"email":        "admin@test.dev",
		"password":     "passwordpassword",
		"display_name": "Admin",
	}, nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
	}

	// Post-setup: register works and the new user is NOT admin.
	resp, body = request(t, "POST", base+"/v1/auth/register", map[string]any{
		"email":        "second@test.dev",
		"password":     "passwordpassword",
		"display_name": "Second",
	}, nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", body, resp.StatusCode, http.StatusCreated)
	}
	if v, ok := body["is_admin"]; ok {
		if v != false {
			t.Fatalf("second user must not be admin: v = %v, want %v", v, false)
		}
	}
}
