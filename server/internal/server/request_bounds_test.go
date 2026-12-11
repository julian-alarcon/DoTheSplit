package server_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// TestRequestBoundsEnforced pins that the spec's input bounds are enforced by
// the request validator (mw.RequestValidator), not just documented: one value
// at the limit passes, one past it is a 400 naming the field.
func TestRequestBoundsEnforced(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL

	alice, cookieA := registerUser(t, base, "bounds-a@test.dev", "passwordpassword", "Alice")
	resp, group := request(t, "POST", base+"/v1/groups", map[string]any{"name": "Bounds", "default_currency": "EUR"}, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create group: status = %d, want %d", resp.StatusCode, http.StatusCreated)
	}
	groupID := group["id"].(string)

	expense := func(amount int64) map[string]any {
		return map[string]any{
			"description": "Bounds", "amount_cents": amount, "payer_id": alice["id"],
			"incurred_at": "2026-12-11T12:00:00Z",
			"mode": "equal", "splits": []map[string]any{{"user_id": alice["id"]}},
		}
	}
	groupFilter := func(n int) string {
		q := url.Values{"q": {"bounds"}}
		for range n {
			q.Add("group_id", groupID)
		}
		return q.Encode()
	}

	cases := []struct {
		name, method, path string
		body               any
		cred               *http.Cookie
		want               int
		msg                string
	}{
		{"amount at max", "POST", "/v1/groups/" + groupID + "/expenses", expense(100_000_000_000), cookieA, http.StatusCreated, ""},
		{"amount over max", "POST", "/v1/groups/" + groupID + "/expenses", expense(100_000_000_001), cookieA, http.StatusBadRequest, `"/amount_cents"`},
		{"group filter at max", "GET", "/v1/search?" + groupFilter(50), nil, cookieA, http.StatusOK, ""},
		{"group filter over max", "GET", "/v1/search?" + groupFilter(51), nil, cookieA, http.StatusBadRequest, "group_id"},
		{"cursor not base64url", "GET", "/v1/groups/" + groupID + "/activity?cursor=a%2Bb", nil, cookieA, http.StatusBadRequest, "cursor"},
		{"password over max", "POST", "/v1/auth/token", map[string]any{"email": "bounds-a@test.dev", "password": strings.Repeat("x", 257)}, nil, http.StatusBadRequest, `"/password"`},
		// Authentication runs first: an anonymous request with a bad body is a 401.
		{"anonymous before bounds", "POST", "/v1/groups", map[string]any{"name": strings.Repeat("x", 81), "default_currency": "EUR"}, nil, http.StatusUnauthorized, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, body := request(t, tc.method, base+tc.path, tc.body, tc.cred)
			if resp.StatusCode != tc.want {
				t.Fatalf("status = %d, want %d (body %v)", resp.StatusCode, tc.want, body)
			}
			if tc.msg != "" {
				if msg, _ := body["message"].(string); !strings.Contains(msg, tc.msg) {
					t.Fatalf("message = %q, want it to name %s", msg, tc.msg)
				}
			}
		})
	}
}
