package server_test

import (
	jsonv2 "encoding/json/v2"
	"net/http"
	"strings"
	"testing"
)

// TestStepUpHeader pins the X-Step-Up-Password convention on the step-up
// DELETEs: the header is the base64 of the UTF-8 password (so non-Latin-1
// passwords survive), it is required, and a malformed value is a 400.
func TestStepUpHeader(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL

	const unicodePW = "pässwörd-日本語-🔑"
	_, cookie := registerUser(t, base, "stepup@test.dev", unicodePW, "Step")

	send := func(header string, set bool) (*http.Response, map[string]any) {
		t.Helper()
		req, err := http.NewRequest(http.MethodDelete, base+"/v1/me", nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if set {
			req.Header.Set("X-Step-Up-Password", header)
		}
		applyAuth(req, cookie)
		resp, err := testHTTPClient.Do(req)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		defer func() { _ = resp.Body.Close() }()
		out := map[string]any{}
		_ = jsonv2.UnmarshalRead(resp.Body, &out)
		return resp, out
	}

	for _, tc := range []struct {
		name, header string
		set          bool
	}{
		{"missing header", "", false},
		{"not base64", "not base64!", true},
		{"raw password", "pässwörd", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, body := send(tc.header, tc.set)
			if resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("status = %d, want %d (body %v)", resp.StatusCode, http.StatusBadRequest, body)
			}
			if msg, _ := body["message"].(string); !strings.Contains(msg, "X-Step-Up-Password") {
				t.Fatalf("message = %q, want it to name X-Step-Up-Password", msg)
			}
		})
	}

	// The correct non-ASCII password deletes the account.
	resp, body := stepUpDelete(t, base+"/v1/me", unicodePW, cookie)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status = %d, want %d (body %v)", resp.StatusCode, http.StatusNoContent, body)
	}
}
