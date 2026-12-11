package server_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// putSMTP configures SMTP through the admin API and returns the response.
func putSMTP(t *testing.T, base string, admin *http.Cookie, body map[string]any) map[string]any {
	t.Helper()
	resp, out := request(t, "PUT", base+"/v1/admin/smtp", body, admin)
	require.Equal(t, http.StatusOK, resp.StatusCode, out)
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
	require.Equal(t, http.StatusNotFound, resp.StatusCode, out)
	resp, out = request(t, "POST", base+"/v1/admin/smtp/send-test", nil, admin)
	require.Equal(t, http.StatusNotFound, resp.StatusCode, out)

	smtpSrv := startFakeSMTP(t)
	putSMTP(t, base, admin, map[string]any{
		"host": smtpSrv.Host, "port": smtpSrv.Port,
		"from_address": "noreply@example.test", "tls_mode": "none",
	})

	// Authz: a regular user is forbidden, anonymous is unauthorized.
	for _, path := range []string{"/v1/admin/smtp/test", "/v1/admin/smtp/send-test"} {
		resp, _ = request(t, "POST", base+path, nil, user)
		require.Equal(t, http.StatusForbidden, resp.StatusCode, path)
		resp, _ = request(t, "POST", base+path, nil, nil)
		require.Equal(t, http.StatusUnauthorized, resp.StatusCode, path)
	}
	require.Empty(t, smtpSrv.messages(), "denied callers must not trigger a send")

	// Healthy server.
	resp, out = request(t, "POST", base+"/v1/admin/smtp/test", nil, admin)
	require.Equal(t, http.StatusOK, resp.StatusCode, out)
	require.Equal(t, true, out["success"], out)
	require.Nil(t, out["error"])

	resp, out = request(t, "POST", base+"/v1/admin/smtp/send-test", nil, admin)
	require.Equal(t, http.StatusOK, resp.StatusCode, out)
	require.Equal(t, true, out["success"], out)
	msgs := smtpSrv.messages()
	require.Len(t, msgs, 1)
	require.Equal(t, []string{"admin@test.dev"}, msgs[0].To, "test email goes to the admin's own address")

	// Rejecting server: the NOOP probe still passes, the real send reports the 5xx.
	smtpSrv.setReject(true)
	resp, out = request(t, "POST", base+"/v1/admin/smtp/send-test", nil, admin)
	require.Equal(t, http.StatusOK, resp.StatusCode, out)
	require.Equal(t, false, out["success"], out)
	require.Contains(t, out["error"], "550")
	require.Len(t, smtpSrv.messages(), 1)

	// Unreachable host: both report failure with a short code.
	putSMTP(t, base, admin, map[string]any{
		"host": "127.0.0.1", "port": closedPort(t),
		"from_address": "noreply@example.test", "tls_mode": "none",
	})
	resp, out = request(t, "POST", base+"/v1/admin/smtp/test", nil, admin)
	require.Equal(t, http.StatusOK, resp.StatusCode, out)
	require.Equal(t, false, out["success"], out)
	require.Equal(t, "dial_timeout", out["error"])

	resp, out = request(t, "POST", base+"/v1/admin/smtp/send-test", nil, admin)
	require.Equal(t, http.StatusOK, resp.StatusCode, out)
	require.Equal(t, false, out["success"], out)
	require.Contains(t, out["error"], "dial")
}

// TestAdminGetUserDetail asserts GET /v1/admin/users/{id} returns the user's
// fields (decrypted email included) and 404/400 for unknown/invalid ids.
func TestAdminGetUserDetail(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL
	adminUser, admin := registerUser(t, base, "admin@test.dev", "passwordpassword", "Admin")
	bob, bobCookie := registerUser(t, base, "bob@test.dev", "passwordpassword", "Bob")

	resp, out := request(t, "GET", base+"/v1/admin/users/"+bob["id"].(string), nil, admin)
	require.Equal(t, http.StatusOK, resp.StatusCode, out)
	require.Equal(t, bob["id"], out["id"])
	require.Equal(t, "bob@test.dev", out["email"])
	require.Equal(t, "Bob", out["display_name"])
	require.Equal(t, "user", out["role"])
	require.Equal(t, false, out["has_avatar"])
	require.EqualValues(t, 1, out["week_start"])
	require.NotEmpty(t, out["created_at"])
	require.Nil(t, out["deleted_at"])
	for _, k := range []string{"password", "password_hash", "email_hash", "email_encrypted"} {
		require.NotContains(t, out, k)
	}

	resp, out = request(t, "GET", base+"/v1/admin/users/"+adminUser["id"].(string), nil, admin)
	require.Equal(t, http.StatusOK, resp.StatusCode, out)
	require.Equal(t, "admin", out["role"])

	resp, out = request(t, "GET", base+"/v1/admin/users/"+uuid.NewString(), nil, admin)
	require.Equal(t, http.StatusNotFound, resp.StatusCode, out)

	resp, _ = request(t, "GET", base+"/v1/admin/users/not-a-uuid", nil, admin)
	require.Equal(t, http.StatusBadRequest, resp.StatusCode)

	resp, _ = request(t, "GET", base+"/v1/admin/users/"+bob["id"].(string), nil, bobCookie)
	require.Equal(t, http.StatusForbidden, resp.StatusCode)
}

// TestAdminGetSmtp asserts GET /v1/admin/smtp is 404 until configured, then
// returns the stored fields with password_set but never the password itself.
func TestAdminGetSmtp(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL
	adminUser, admin := registerUser(t, base, "admin@test.dev", "passwordpassword", "Admin")
	_, user := registerUser(t, base, "user@test.dev", "passwordpassword", "User")

	resp, out := request(t, "GET", base+"/v1/admin/smtp", nil, admin)
	require.Equal(t, http.StatusNotFound, resp.StatusCode, out)

	const secret = "sup3r-s3cret-smtp-pass"
	put := putSMTP(t, base, admin, map[string]any{
		"host": "mail.example.test", "port": 587, "username": "mailer",
		"from_address": "noreply@example.test", "tls_mode": "none",
		"smtp_password": secret, "allow_plaintext_credentials": true,
	})
	require.Equal(t, true, put["password_set"])

	resp, raw := rawRequest(t, "GET", base+"/v1/admin/smtp", nil, admin)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(raw))
	require.NotContains(t, string(raw), secret, "SMTP password must never be returned")
	require.False(t, strings.Contains(string(raw), "smtp_password"))

	resp, out = request(t, "GET", base+"/v1/admin/smtp", nil, admin)
	require.Equal(t, http.StatusOK, resp.StatusCode, out)
	require.Equal(t, "mail.example.test", out["host"])
	require.EqualValues(t, 587, out["port"])
	require.Equal(t, "mailer", out["username"])
	require.Equal(t, "noreply@example.test", out["from_address"])
	require.Equal(t, "none", out["tls_mode"])
	require.Equal(t, true, out["password_set"])
	require.Equal(t, adminUser["id"], out["updated_by"])
	require.NotEmpty(t, out["updated_at"])
	require.NotContains(t, out, "password")

	// A null smtp_password keeps the stored one; still never echoed.
	put = putSMTP(t, base, admin, map[string]any{
		"host": "mail.example.test", "port": 2525, "username": "mailer",
		"from_address": "noreply@example.test", "tls_mode": "none",
		"smtp_password": nil, "allow_plaintext_credentials": true,
	})
	require.Equal(t, true, put["password_set"])
	require.EqualValues(t, 2525, put["port"])

	resp, _ = request(t, "GET", base+"/v1/admin/smtp", nil, user)
	require.Equal(t, http.StatusForbidden, resp.StatusCode)
	resp, _ = request(t, "GET", base+"/v1/admin/smtp", nil, nil)
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
}
