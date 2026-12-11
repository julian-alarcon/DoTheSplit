package service

import (
	jsonv2 "encoding/json/v2"
	"testing"
)

// TestNotificationPrefsStoredShape pins the stored blob: off flags are omitted
// (omitzero; under json/v2 omitempty would no longer drop false).
func TestNotificationPrefsStoredShape(t *testing.T) {
	b, err := jsonv2.Marshal(NotificationPrefs{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if string(b) != `{}` {
		t.Fatalf("string(b) = %q, want %q", string(b), `{}`)
	}

	b, err = jsonv2.Marshal(NotificationPrefs{NotifySettlement: true})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if string(b) != `{"notify_settlement":true}` {
		t.Fatalf("string(b) = %q, want %q", string(b), `{"notify_settlement":true}`)
	}
}
