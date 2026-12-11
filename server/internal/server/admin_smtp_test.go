package server_test

import (
	"net/http"
	"reflect"
	"strings"
	"testing"
	"uuid"
)

// putSMTP configures SMTP through the admin API and returns the response.
func putSMTP(t *testing.T, base string, admin *http.Cookie, body map[string]any) map[string]any {
	t.Helper()
	resp, out := request(t, "PUT", base+"/v1/admin/smtp", body, admin)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusOK)
	}
	return out
}

// TestAdminSmtpTestEndpoints covers POST /v1/admin/smtp/test (NOOP probe) and
// POST /v1/admin/smtp/send-test (synchronous real send) against a fake SMTP
// server: not configured, healthy, rejecting, and unreachable.
func TestAdminSmtpTestEndpoints(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL
	_, admin := registerUser(t, base, "admin@test.dev", "passwordpassword", "Admin")
	_, user := registerUser(t, base, "user@test.dev", "passwordpassword", "User")

	// Not configured: both 404.
	resp, out := request(t, "POST", base+"/v1/admin/smtp/test", nil, admin)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusNotFound)
	}
	resp, out = request(t, "POST", base+"/v1/admin/smtp/send-test", nil, admin)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusNotFound)
	}

	smtpSrv := startFakeSMTP(t)
	putSMTP(t, base, admin, map[string]any{
		"host": smtpSrv.Host, "port": smtpSrv.Port,
		"from_address": "noreply@example.test", "tls_mode": "none",
	})

	// Authz: a regular user is forbidden, anonymous is unauthorized.
	for _, path := range []string{"/v1/admin/smtp/test", "/v1/admin/smtp/send-test"} {
		resp, _ = request(t, "POST", base+path, nil, user)
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("%s: resp.StatusCode = %v, want %v", path, resp.StatusCode, http.StatusForbidden)
		}
		resp, _ = request(t, "POST", base+path, nil, nil)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s: resp.StatusCode = %v, want %v", path, resp.StatusCode, http.StatusUnauthorized)
		}
	}
	if got := smtpSrv.messages(); len(got) != 0 {
		t.Fatalf("denied callers must not trigger a send: smtpSrv.messages() = %v, want empty", got)
	}

	// Healthy server.
	resp, out = request(t, "POST", base+"/v1/admin/smtp/test", nil, admin)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusOK)
	}
	if out["success"] != true {
		t.Fatalf(`%+v: out["success"] = %v, want %v`, out, out["success"], true)
	}
	if out["error"] != nil {
		t.Fatalf(`out["error"] = %v, want nil`, out["error"])
	}

	resp, out = request(t, "POST", base+"/v1/admin/smtp/send-test", nil, admin)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusOK)
	}
	if out["success"] != true {
		t.Fatalf(`%+v: out["success"] = %v, want %v`, out, out["success"], true)
	}
	msgs := smtpSrv.messages()
	if len(msgs) != 1 {
		t.Fatalf("len(msgs) = %d, want %d", len(msgs), 1)
	}
	if want := []string{"admin@test.dev"}; !reflect.DeepEqual(msgs[0].To, want) {
		t.Fatalf("test email goes to the admin's own address: msgs[0].To = %v, want %v", msgs[0].To, want)
	}

	// Rejecting server: the NOOP probe still passes, the real send reports the 5xx.
	smtpSrv.setReject(true)
	resp, out = request(t, "POST", base+"/v1/admin/smtp/send-test", nil, admin)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusOK)
	}
	if out["success"] != false {
		t.Fatalf(`%+v: out["success"] = %v, want %v`, out, out["success"], false)
	}
	if got, _ := out["error"].(string); !strings.Contains(got, "550") {
		t.Fatalf(`out["error"] = %q, want it to contain %v`, got, "550")
	}
	if got := smtpSrv.messages(); len(got) != 1 {
		t.Fatalf("len(smtpSrv.messages()) = %d, want %d", len(got), 1)
	}

	// Unreachable host: both report failure with a short code.
	putSMTP(t, base, admin, map[string]any{
		"host": "127.0.0.1", "port": closedPort(t),
		"from_address": "noreply@example.test", "tls_mode": "none",
	})
	resp, out = request(t, "POST", base+"/v1/admin/smtp/test", nil, admin)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusOK)
	}
	if out["success"] != false {
		t.Fatalf(`%+v: out["success"] = %v, want %v`, out, out["success"], false)
	}
	if out["error"] != "dial_timeout" {
		t.Fatalf(`out["error"] = %v, want %v`, out["error"], "dial_timeout")
	}

	resp, out = request(t, "POST", base+"/v1/admin/smtp/send-test", nil, admin)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusOK)
	}
	if out["success"] != false {
		t.Fatalf(`%+v: out["success"] = %v, want %v`, out, out["success"], false)
	}
	if got, _ := out["error"].(string); !strings.Contains(got, "dial") {
		t.Fatalf(`out["error"] = %q, want it to contain %v`, got, "dial")
	}
}

// TestAdminGetUserDetail asserts GET /v1/admin/users/{id} returns the user's
// fields (decrypted email included) and 404/400 for unknown/invalid ids.
func TestAdminGetUserDetail(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL
	adminUser, admin := registerUser(t, base, "admin@test.dev", "passwordpassword", "Admin")
	bob, bobCookie := registerUser(t, base, "bob@test.dev", "passwordpassword", "Bob")

	resp, out := request(t, "GET", base+"/v1/admin/users/"+bob["id"].(string), nil, admin)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusOK)
	}
	if !reflect.DeepEqual(out["id"], bob["id"]) {
		t.Fatalf(`out["id"] = %v, want %v`, out["id"], bob["id"])
	}
	if out["email"] != "bob@test.dev" {
		t.Fatalf(`out["email"] = %v, want %v`, out["email"], "bob@test.dev")
	}
	if out["display_name"] != "Bob" {
		t.Fatalf(`out["display_name"] = %v, want %v`, out["display_name"], "Bob")
	}
	if out["role"] != "user" {
		t.Fatalf(`out["role"] = %v, want %v`, out["role"], "user")
	}
	if out["has_avatar"] != false {
		t.Fatalf(`out["has_avatar"] = %v, want %v`, out["has_avatar"], false)
	}
	if got, ok := out["week_start"].(float64); !ok || got != 1 {
		t.Fatalf(`out["week_start"] = %v, want %v`, out["week_start"], 1)
	}
	if got, _ := out["created_at"].(string); got == "" {
		t.Fatalf(`out["created_at"] = %v, want a non-empty string`, out["created_at"])
	}
	if out["deleted_at"] != nil {
		t.Fatalf(`out["deleted_at"] = %v, want nil`, out["deleted_at"])
	}
	for _, k := range []string{"password", "password_hash", "email_hash", "email_encrypted"} {
		if _, ok := out[k]; ok {
			t.Fatalf("out = %v, want it not to contain %v", out, k)
		}
	}

	resp, out = request(t, "GET", base+"/v1/admin/users/"+adminUser["id"].(string), nil, admin)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusOK)
	}
	if out["role"] != "admin" {
		t.Fatalf(`out["role"] = %v, want %v`, out["role"], "admin")
	}

	resp, out = request(t, "GET", base+"/v1/admin/users/"+uuid.New().String(), nil, admin)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusNotFound)
	}

	resp, _ = request(t, "GET", base+"/v1/admin/users/not-a-uuid", nil, admin)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusBadRequest)
	}

	resp, _ = request(t, "GET", base+"/v1/admin/users/"+bob["id"].(string), nil, bobCookie)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusForbidden)
	}
}

// TestAdminGetSmtp asserts GET /v1/admin/smtp is 404 until configured, then
// returns the stored fields with password_set but never the password itself.
func TestAdminGetSmtp(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL
	adminUser, admin := registerUser(t, base, "admin@test.dev", "passwordpassword", "Admin")
	_, user := registerUser(t, base, "user@test.dev", "passwordpassword", "User")

	resp, out := request(t, "GET", base+"/v1/admin/smtp", nil, admin)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusNotFound)
	}

	const secret = "sup3r-s3cret-smtp-pass"
	put := putSMTP(t, base, admin, map[string]any{
		"host": "mail.example.test", "port": 587, "username": "mailer",
		"from_address": "noreply@example.test", "tls_mode": "none",
		"smtp_password": secret, "allow_plaintext_credentials": true,
	})
	if put["password_set"] != true {
		t.Fatalf(`put["password_set"] = %v, want %v`, put["password_set"], true)
	}

	resp, raw := rawRequest(t, "GET", base+"/v1/admin/smtp", nil, admin)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%s: resp.StatusCode = %v, want %v", string(raw), resp.StatusCode, http.StatusOK)
	}
	if strings.Contains(string(raw), secret) {
		t.Fatalf("SMTP password must never be returned: string(raw) = %q, want it not to contain %v", string(raw), secret)
	}
	if strings.Contains(string(raw), "smtp_password") {
		t.Fatalf(`strings.Contains(string(raw), "smtp_password") = true, want false`)
	}

	resp, out = request(t, "GET", base+"/v1/admin/smtp", nil, admin)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusOK)
	}
	if out["host"] != "mail.example.test" {
		t.Fatalf(`out["host"] = %v, want %v`, out["host"], "mail.example.test")
	}
	if got, ok := out["port"].(float64); !ok || got != 587 {
		t.Fatalf(`out["port"] = %v, want %v`, out["port"], 587)
	}
	if out["username"] != "mailer" {
		t.Fatalf(`out["username"] = %v, want %v`, out["username"], "mailer")
	}
	if out["from_address"] != "noreply@example.test" {
		t.Fatalf(`out["from_address"] = %v, want %v`, out["from_address"], "noreply@example.test")
	}
	if out["tls_mode"] != "none" {
		t.Fatalf(`out["tls_mode"] = %v, want %v`, out["tls_mode"], "none")
	}
	if out["password_set"] != true {
		t.Fatalf(`out["password_set"] = %v, want %v`, out["password_set"], true)
	}
	if !reflect.DeepEqual(out["updated_by"], adminUser["id"]) {
		t.Fatalf(`out["updated_by"] = %v, want %v`, out["updated_by"], adminUser["id"])
	}
	if got, _ := out["updated_at"].(string); got == "" {
		t.Fatalf(`out["updated_at"] = %v, want a non-empty string`, out["updated_at"])
	}
	if _, ok := out["password"]; ok {
		t.Fatalf("out = %v, want it not to contain %v", out, "password")
	}

	// A null smtp_password keeps the stored one; still never echoed.
	put = putSMTP(t, base, admin, map[string]any{
		"host": "mail.example.test", "port": 2525, "username": "mailer",
		"from_address": "noreply@example.test", "tls_mode": "none",
		"smtp_password": nil, "allow_plaintext_credentials": true,
	})
	if put["password_set"] != true {
		t.Fatalf(`put["password_set"] = %v, want %v`, put["password_set"], true)
	}
	if got, ok := put["port"].(float64); !ok || got != 2525 {
		t.Fatalf(`put["port"] = %v, want %v`, put["port"], 2525)
	}

	resp, _ = request(t, "GET", base+"/v1/admin/smtp", nil, user)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusForbidden)
	}
	resp, _ = request(t, "GET", base+"/v1/admin/smtp", nil, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusUnauthorized)
	}
}
