package server_test

import (
	jsonv2 "encoding/json/v2"
	"net/http"
	"strings"
	"testing"
)

// postRaw sends body bytes verbatim, so tests can build JSON that a normal
// encoder would never produce (duplicate keys, invalid UTF-8, trailing data).
func postRaw(t *testing.T, method, url, body string, cred *http.Cookie) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	applyAuth(req, cred)
	resp, err := testHTTPClient.Do(req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out map[string]any
	_ = jsonv2.UnmarshalRead(resp.Body, &out)
	return resp.StatusCode, out
}

// TestStrictJSONBodyShape pins the encoding/json/v2 rules in bindStrictJSON:
// bodies a lenient parser would accept are 400s, with a message that names
// the problem and never leaks Go type names.
func TestStrictJSONBodyShape(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL
	_, alice := registerUser(t, base, "alice@test.dev", "passwordpassword", "Alice")
	groupURL := base + "/v1/groups/00000000-0000-0000-0000-000000000001"

	for _, tc := range []struct {
		name, method, url, body, want string
		cred                          *http.Cookie
	}{
		{"duplicate key", "POST", base + "/v1/auth/token",
			`{"email":"alice@test.dev","email":"x@test.dev","password":"passwordpassword"}`,
			`duplicate object member name "email"`, nil},
		{"case variant key", "POST", base + "/v1/auth/token",
			`{"Email":"alice@test.dev","password":"passwordpassword"}`,
			`unknown field "Email"`, nil},
		{"invalid utf8", "POST", base + "/v1/auth/token",
			"{\"email\":\"alice\xff@test.dev\",\"password\":\"passwordpassword\"}",
			"invalid UTF-8", nil},
		{"trailing data", "POST", base + "/v1/auth/token",
			`{"email":"alice@test.dev","password":"passwordpassword"} {}`,
			"invalid JSON body", nil},
		{"empty body", "POST", base + "/v1/auth/token", ``,
			"empty or truncated body", nil},
		{"nested unknown field", "PATCH", groupURL,
			`{"default_split":[{"user_id":"00000000-0000-0000-0000-000000000002","basis_points":10000,"weight":1}]}`,
			`unknown field "weight" at "/default_split/0"`, alice},
		{"wrong type", "PATCH", groupURL, `{"name":42}`,
			`invalid value at "/name"`, alice},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, out := postRaw(t, tc.method, tc.url, tc.body, tc.cred)
			if status != http.StatusBadRequest {
				t.Fatalf("%+v: status = %v, want %v", out, status, http.StatusBadRequest)
			}
			if out["code"] != "bad_request" {
				t.Fatalf(`out["code"] = %v, want %v`, out["code"], "bad_request")
			}
			msg, _ := out["message"].(string)
			if !strings.Contains(msg, tc.want) {
				t.Fatalf("msg = %q, want it to contain %v", msg, tc.want)
			}
			if strings.Contains(msg, "apigen.") {
				t.Fatalf("must not leak Go type names: msg = %q, want it not to contain %v", msg, "apigen.")
			}
			if strings.Contains(msg, "Go ") {
				t.Fatalf("must not leak Go type names: msg = %q, want it not to contain %v", msg, "Go ")
			}
		})
	}

	// Sanity: the same endpoint still accepts a well-formed body.
	status, out := postRaw(t, "POST", base+"/v1/auth/token",
		`{"email":"alice@test.dev","password":"passwordpassword"}`, nil)
	if status != http.StatusOK {
		t.Fatalf("%+v: status = %v, want %v", out, status, http.StatusOK)
	}
}
