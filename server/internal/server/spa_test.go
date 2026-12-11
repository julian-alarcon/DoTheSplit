package server_test

import (
	"net/http"
	"strings"
	"testing"
)

// TestSPAFallbackServesShell asserts that unknown extensionless paths fall
// back to the embedded SPA shell (client-side routing), while /v1 routes are
// untouched by the catch-all and a missing asset is a real 404.
func TestSPAFallbackServesShell(t *testing.T) {
	if testing.Short() {
		t.Skip("integration: needs Docker/testcontainers")
	}
	ts := setup(t)
	base := ts.srv.URL

	// Deep link to a client route returns the HTML shell with a strict CSP.
	resp, body := rawRequest(t, "GET", base+"/groups/123", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	if got := resp.Header.Get("Content-Type"); !strings.Contains(got, "text/html") {
		t.Fatalf(`resp.Header.Get("Content-Type") = %q, want it to contain %v`, got, "text/html")
	}
	if got := resp.Header.Get("Content-Security-Policy"); !strings.Contains(got, "script-src 'self'") {
		t.Fatalf(`resp.Header.Get("Content-Security-Policy") = %q, want it to contain %v`, got, "script-src 'self'")
	}
	if got := resp.Header.Get("Content-Security-Policy"); strings.Contains(got, "'unsafe-inline' 'self' http") {
		t.Fatalf(`resp.Header.Get("Content-Security-Policy") = %q, want it not to contain %v`, got, "'unsafe-inline' 'self' http")
	}
	if !strings.Contains(string(body), "<html") && !strings.Contains(string(body), "<!doctype") {
		t.Fatalf(`strings.Contains(string(body), "<html") || strings.Contains(string(body), "<!doctype") = false, want true`)
	}

	// The root path also serves the shell.
	resp, _ = rawRequest(t, "GET", base+"/", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}

	// The theme-boot script is served same-origin as real JS. It's referenced
	// without defer from index.html and the strict CSP forbids inline scripts,
	// so it must resolve to an actual file (not the SPA shell fallback).
	resp, body = rawRequest(t, "GET", base+"/theme-boot.js", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	if got := resp.Header.Get("Content-Type"); !strings.Contains(got, "javascript") {
		t.Fatalf(`resp.Header.Get("Content-Type") = %q, want it to contain %v`, got, "javascript")
	}
	if !strings.Contains(string(body), "dts_theme") {
		t.Fatalf("string(body) = %q, want it to contain %v", string(body), "dts_theme")
	}

	// A missing hashed asset is a genuine 404, not a shell fallback.
	resp, _ = rawRequest(t, "GET", base+"/assets/does-not-exist.js", nil, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusNotFound)
	}

	// PWA artifacts are served same-origin with the right content-types. The SW
	// must resolve to real JS (referenced by the CSP-clean registerSW import),
	// the manifest needs an explicit type (Go's mime table lacks .webmanifest),
	// and the icons are real PNGs.
	resp, body = rawRequest(t, "GET", base+"/sw.js", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	if got := resp.Header.Get("Content-Type"); !strings.Contains(got, "javascript") {
		t.Fatalf(`resp.Header.Get("Content-Type") = %q, want it to contain %v`, got, "javascript")
	}
	if !strings.Contains(string(body), "workbox") {
		t.Fatalf("string(body) = %q, want it to contain %v", string(body), "workbox")
	}

	resp, _ = rawRequest(t, "GET", base+"/manifest.webmanifest", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	if got := resp.Header.Get("Content-Type"); got != "application/manifest+json" {
		t.Fatalf(`resp.Header.Get("Content-Type") = %q, want %q`, got, "application/manifest+json")
	}

	resp, _ = rawRequest(t, "GET", base+"/pwa-512.png", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	if got := resp.Header.Get("Content-Type"); !strings.Contains(got, "image/png") {
		t.Fatalf(`resp.Header.Get("Content-Type") = %q, want it to contain %v`, got, "image/png")
	}

	// An unknown /v1 path is still handled by the API (JSON 404-ish), never the
	// SPA shell.
	resp, _ = rawRequest(t, "GET", base+"/v1/nope", nil, nil)
	if resp.StatusCode == http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want anything else", resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Type"); strings.Contains(got, "text/html") {
		t.Fatalf(`resp.Header.Get("Content-Type") = %q, want it not to contain %v`, got, "text/html")
	}
}
