package crypto

import (
	"bytes"
	"crypto/rand"
	"testing"
)

func randomKey(t *testing.T) []byte {
	t.Helper()
	k := make([]byte, 32)
	_, err := rand.Read(k)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	return k
}

func TestPasswordRoundTrip(t *testing.T) {
	pepper := randomKey(t)
	hash, err := HashPassword("correct horse battery staple", pepper)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	ok, err := VerifyPassword(hash, "correct horse battery staple", pepper)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !ok {
		t.Fatalf("ok = false, want true")
	}

	ok, err = VerifyPassword(hash, "wrong password", pepper)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ok {
		t.Fatalf("ok = true, want false")
	}
}

func TestEmailHashDeterministic(t *testing.T) {
	c, err := NewEmailCipher(randomKey(t), randomKey(t))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(
		c.HashEmail("Alice@Example.com "),
		c.HashEmail("alice@example.com"),
	) {
		t.Fatalf(`bytes.Equal( c.HashEmail("Alice@Example.com "), c.HashEmail("alice@example.com"), ) = false, want true`)
	}
}

func TestEmailEncryptRoundTrip(t *testing.T) {
	c, err := NewEmailCipher(randomKey(t), randomKey(t))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	blob, err := c.Encrypt("alice@example.com")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got, err := c.Decrypt(blob)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "alice@example.com" {
		t.Fatalf("got = %q, want %q", got, "alice@example.com")
	}
}
