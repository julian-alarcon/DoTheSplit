package handlers

import (
	"reflect"
	"testing"
)

func TestCamelCase(t *testing.T) {
	for in, want := range map[string]string{
		"amount_cents": "amountCents", "notes": "notes", "category_id": "categoryId", "": "",
	} {
		if got := camelCase(in); got != want {
			t.Errorf("camelCase(%q) = %q, want %q", in, got, want)
		}
	}
	got := camelKeys(map[string]any{"target_email": "x", "nested": []any{map[string]any{"old_role": "a"}}})
	want := map[string]any{"targetEmail": "x", "nested": []any{map[string]any{"oldRole": "a"}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("camelKeys = %v, want %v", got, want)
	}
}
