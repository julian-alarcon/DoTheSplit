package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestFixedWindowLimiterQuota(t *testing.T) {
	l := newFixedWindowLimiter(2)
	start := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)

	q := l.allow("k", start)
	if !q.allowed || q.remaining != 1 || q.reset != time.Minute {
		t.Fatalf("first hit = %+v, want allowed, 1 remaining, 1m reset", q)
	}
	q = l.allow("k", start.Add(20*time.Second))
	if !q.allowed || q.remaining != 0 || q.reset != 40*time.Second {
		t.Fatalf("second hit = %+v, want allowed, 0 remaining, 40s reset", q)
	}
	q = l.allow("k", start.Add(30*time.Second))
	if q.allowed || q.remaining != 0 {
		t.Fatalf("third hit = %+v, want rejected", q)
	}
	// A new window starts once the minute has passed.
	q = l.allow("k", start.Add(time.Minute))
	if !q.allowed || q.remaining != 1 {
		t.Fatalf("hit in next window = %+v, want allowed, 1 remaining", q)
	}
}

func TestRateLimiterHeaders(t *testing.T) {
	ip, err := NewTrustedProxies(nil)
	if err != nil {
		t.Fatalf("NewTrustedProxies: %v", err)
	}
	h := ipRateLimiter("test", 1, ip)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	do := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/auth/token", nil))
		return rec
	}

	rec := do()
	if rec.Code != http.StatusNoContent {
		t.Fatalf("first request status = %d, want %d", rec.Code, http.StatusNoContent)
	}
	if got := rec.Header().Get("RateLimit-Limit"); got != "1" {
		t.Fatalf("RateLimit-Limit = %q, want %q", got, "1")
	}
	if got := rec.Header().Get("RateLimit-Remaining"); got != "0" {
		t.Fatalf("RateLimit-Remaining = %q, want %q", got, "0")
	}
	if got := rec.Header().Get("Retry-After"); got != "" {
		t.Fatalf("Retry-After = %q on an allowed request, want none", got)
	}

	rec = do()
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("second request status = %d, want %d", rec.Code, http.StatusTooManyRequests)
	}
	reset, retry := rec.Header().Get("RateLimit-Reset"), rec.Header().Get("Retry-After")
	if retry == "" || retry != reset {
		t.Fatalf("Retry-After = %q, RateLimit-Reset = %q, want equal and set", retry, reset)
	}
}
