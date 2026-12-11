package server_test

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"strings"
	"testing"

	"github.com/julian-alarcon/dothesplit/server/internal/service"
)

// makeClientSizedPNG returns a fresh RGBA PNG of the avatar pipeline's client
// side length, filled with the given uniform color, base64-encoded.
func makeClientSizedPNG(t *testing.T, r, g, b uint8) string {
	t.Helper()
	n := service.AvatarClientSize
	img := image.NewRGBA(image.Rect(0, 0, n, n))
	for y := range n {
		for x := range n {
			img.Set(x, y, color.RGBA{r, g, b, 0xff})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode(&buf, img): %v", err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func makeWrongSizePNG(t *testing.T, w, h int) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode(&buf, img): %v", err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func TestMeFlows(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL

	_, cookieA := registerUser(t, base, "me-a@test.dev", "passwordpassword", "Alice")

	// --- Rename ---
	resp, _ := request(t, "PATCH", base+"/v1/me", map[string]any{
		"display_name": "Alice Renamed",
	}, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	_, me := request(t, "GET", base+"/v1/me", nil, cookieA)
	if me["display_name"] != "Alice Renamed" {
		t.Fatalf(`me["display_name"] = %v, want %v`, me["display_name"], "Alice Renamed")
	}

	// --- Change password ---
	// Wrong old password → 401
	resp, _ = request(t, "POST", base+"/v1/me/password", map[string]any{
		"old_password": "wrongwrongwrong",
		"new_password": "newpasswordlong",
	}, cookieA)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusUnauthorized)
	}

	// Right old password → 200 with a fresh token pair in the body. The change
	// revokes every refresh-token chain and mints a new one so the caller stays
	// logged in; we capture the new access token for the rest of the test.
	resp, pwOut := request(t, "POST", base+"/v1/me/password", map[string]any{
		"old_password": "passwordpassword",
		"new_password": "newpasswordlong",
	}, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	newAccess, _ := pwOut["access_token"].(string)
	if newAccess == "" {
		t.Fatalf("change-password must return a fresh access token: newAccess is empty, want non-empty")
	}
	newCookie := bearerCred(newAccess)

	// The fresh access token works.
	resp, _ = request(t, "GET", base+"/v1/me", nil, newCookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}

	// The old password no longer issues tokens; the new one does.
	resp, _ = request(t, "POST", base+"/v1/auth/token", map[string]any{
		"email": "me-a@test.dev", "password": "passwordpassword",
	}, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusUnauthorized)
	}
	resp, _ = request(t, "POST", base+"/v1/auth/token", map[string]any{
		"email": "me-a@test.dev", "password": "newpasswordlong",
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}

	// --- Avatar ---
	_, me = request(t, "GET", base+"/v1/me", nil, newCookie)
	if me["has_avatar"].(bool) {
		t.Fatalf(`me["has_avatar"].(bool) = true, want false`)
	}

	// Bad: non-PNG.
	resp, _ = request(t, "PUT", base+"/v1/me/avatar", map[string]any{
		"png_base64": base64.StdEncoding.EncodeToString([]byte("not a png")),
	}, newCookie)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusBadRequest)
	}

	// Bad: PNG of the wrong size.
	resp, _ = request(t, "PUT", base+"/v1/me/avatar", map[string]any{
		"png_base64": makeWrongSizePNG(t, 16, 16),
	}, newCookie)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusBadRequest)
	}

	// Bad: oversized blob (lots of base64 padding → decoded body > 1024 bytes).
	resp, _ = request(t, "PUT", base+"/v1/me/avatar", map[string]any{
		"png_base64": base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x00}, 1100)),
	}, newCookie)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusBadRequest)
	}

	// Good: proper client-sized PNG.
	goodPNG := makeClientSizedPNG(t, 0xff, 0x00, 0x66)
	resp, _ = request(t, "PUT", base+"/v1/me/avatar", map[string]any{
		"png_base64": goodPNG,
	}, newCookie)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusNoContent)
	}

	_, me = request(t, "GET", base+"/v1/me", nil, newCookie)
	if !me["has_avatar"].(bool) {
		t.Fatalf(`me["has_avatar"].(bool) = false, want true`)
	}
	if got, _ := me["avatar_updated_at"].(string); got == "" {
		t.Fatalf(`me["avatar_updated_at"] = %v, want a non-empty string`, me["avatar_updated_at"])
	}

	// Download own avatar. The server upscales the validated client-sized PNG
	// to AvatarRenderSize square via nearest-neighbour before storing it, so
	// the served bitmap should be large and crisp regardless of any CSS
	// rendering hints on the client.
	myID := me["id"].(string)
	resp, body := rawRequest(t, "GET", base+"/v1/users/"+myID+"/avatar", nil, newCookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	if got := resp.Header.Get("Content-Type"); got != "image/png" {
		t.Fatalf(`resp.Header.Get("Content-Type") = %q, want %q`, got, "image/png")
	}
	servedImg, err := png.Decode(bytes.NewReader(body))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := servedImg.Bounds().Dx(); got != service.AvatarRenderSize {
		t.Fatalf("servedImg.Bounds().Dx() = %v, want %v", got, service.AvatarRenderSize)
	}
	if got := servedImg.Bounds().Dy(); got != service.AvatarRenderSize {
		t.Fatalf("servedImg.Bounds().Dy() = %v, want %v", got, service.AvatarRenderSize)
	}

	// A stranger (not in any shared group) cannot fetch the avatar.
	_, cookieStranger := registerUser(t, base, "stranger@test.dev", "passwordpassword", "Stranger")
	resp, _ = rawRequest(t, "GET", base+"/v1/users/"+myID+"/avatar", nil, cookieStranger)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusForbidden)
	}

	// Add stranger to a shared group → avatar becomes visible.
	_, groupBody := request(t, "POST", base+"/v1/groups",
		map[string]any{"name": "Shared"}, newCookie)
	groupID := groupBody["id"].(string)
	resp, _ = request(t, "POST", base+"/v1/groups/"+groupID+"/members",
		map[string]any{"email": "stranger@test.dev"}, newCookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
	}
	resp, _ = rawRequest(t, "GET", base+"/v1/users/"+myID+"/avatar", nil, cookieStranger)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}

	// Clear avatar.
	resp, _ = request(t, "DELETE", base+"/v1/me/avatar", nil, newCookie)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusNoContent)
	}
	_, me = request(t, "GET", base+"/v1/me", nil, newCookie)
	if me["has_avatar"].(bool) {
		t.Fatalf(`me["has_avatar"].(bool) = true, want false`)
	}
	resp, _ = rawRequest(t, "GET", base+"/v1/users/"+myID+"/avatar", nil, newCookie)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusNotFound)
	}
}

func TestDeleteMe(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL

	userA, cookieA := registerUser(t, base, "delete-me@test.dev", "passwordpassword", "Deleter")
	userAID := userA["id"].(string)

	// Create a group + expense so we can verify the tombstone on historical data.
	_, groupBody := request(t, "POST", base+"/v1/groups",
		map[string]any{"name": "Ledger"}, cookieA)
	groupID := groupBody["id"].(string)
	_, _ = request(t, "POST", base+"/v1/groups/"+groupID+"/expenses", map[string]any{
		"description":  "Paid by future-deleted",
		"amount_cents": 1000,
		"payer_id":     userAID,
		"mode":         "equal",
		"splits":       []map[string]any{{"user_id": userAID}},
	}, cookieA)

	// Wrong password is rejected and the account stays alive.
	resp, _ := request(t, "DELETE", base+"/v1/me",
		map[string]any{"password": "not-the-real-one"}, cookieA)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusUnauthorized)
	}
	resp, _ = request(t, "GET", base+"/v1/me", nil, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}

	// Delete the account with the correct password.
	resp, _ = request(t, "DELETE", base+"/v1/me",
		map[string]any{"password": "passwordpassword"}, cookieA)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusNoContent)
	}

	// The account is tombstoned: the bearer token resolves the user, sees
	// deleted_at, and /me now returns 401.
	resp, _ = request(t, "GET", base+"/v1/me", nil, cookieA)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusUnauthorized)
	}

	// Token login with the old credentials no longer works.
	resp, _ = request(t, "POST", base+"/v1/auth/token", map[string]any{
		"email": "delete-me@test.dev", "password": "passwordpassword",
	}, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusUnauthorized)
	}

	// Re-registering with the same email works (the partial unique index
	// ignores soft-deleted rows).
	userB, _ := registerUser(t, base, "delete-me@test.dev", "passwordpassword", "Revival")
	if userB["id"].(string) == userAID {
		t.Fatalf(`userB["id"].(string) = %q, want anything else`, userB["id"].(string))
	}

	// The tombstone display_name must reference the deleted user's UUID.
	tombstone, err := ts.raw().UserDisplayName(t.Context(), userAID)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.HasPrefix(tombstone, "Deleted user #") {
		t.Fatalf(`got %q: strings.HasPrefix(tombstone, "Deleted user #") = false, want true`, tombstone)
	}
	if !strings.Contains(tombstone, strings.Split(userAID, "-")[0]) {
		t.Fatalf("tombstone = %q, want it to contain %v", tombstone, strings.Split(userAID, "-")[0])
	}
}
