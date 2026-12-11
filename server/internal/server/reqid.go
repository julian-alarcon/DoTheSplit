package server

import (
	"crypto/rand"
	"encoding/hex"
)

func randomID() string {
	b := make([]byte, 8)
	rand.Read(b) // never fails (Go 1.24+)
	return hex.EncodeToString(b)
}
