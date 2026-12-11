package service

import (
	"testing"
	"time"
	"uuid"

	"github.com/golang-jwt/jwt/v5"
)

// TestParseAccessTokenClaims pins that a correctly signed token is still
// rejected without exp, with exp in the past, or with iat in the future.
func TestParseAccessTokenClaims(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	s := &AuthService{jwtKey: key, accessTTL: 15 * time.Minute}
	uid := uuid.New()
	now := time.Now()
	sign := func(c jwt.RegisteredClaims) string {
		tok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, c).SignedString(key)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		return tok
	}

	good, err := s.signAccessToken(uid)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got, err := s.parseAccessToken(good)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != uid {
		t.Fatalf("got = %v, want %v", got, uid)
	}

	for name, c := range map[string]jwt.RegisteredClaims{
		"no exp":     {Subject: uid.String(), IssuedAt: jwt.NewNumericDate(now)},
		"future iat": {Subject: uid.String(), IssuedAt: jwt.NewNumericDate(now.Add(time.Hour)), ExpiresAt: jwt.NewNumericDate(now.Add(2 * time.Hour))},
		"expired":    {Subject: uid.String(), IssuedAt: jwt.NewNumericDate(now.Add(-time.Hour)), ExpiresAt: jwt.NewNumericDate(now.Add(-time.Minute))},
	} {
		_, err := s.parseAccessToken(sign(c))
		if err == nil {
			t.Fatalf("%s: err: expected an error, got nil", name)
		}
	}
}
