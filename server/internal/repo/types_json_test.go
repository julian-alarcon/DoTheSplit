package repo

import (
	jsonv2 "encoding/json/v2"
	"reflect"
	"testing"
	"uuid"
)

// TestSplitTemplateStoredShape pins recurring_expenses.split_template: a zero
// value is omitted (omitzero) and existing rows still decode.
func TestSplitTemplateStoredShape(t *testing.T) {
	id := uuid.MustParse("00000000-0000-0000-0000-0000000000aa")
	b, err := jsonv2.Marshal([]SplitTemplateEntry{{UserID: id}, {UserID: id, Value: 250}})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if string(b) != `[{"user_id":"00000000-0000-0000-0000-0000000000aa"},{"user_id":"00000000-0000-0000-0000-0000000000aa","value":250}]` {
		t.Fatalf("string(b) = %q, want %q", string(b), `[{"user_id":"00000000-0000-0000-0000-0000000000aa"},{"user_id":"00000000-0000-0000-0000-0000000000aa","value":250}]`)
	}

	var back []SplitTemplateEntry
	if err := jsonv2.Unmarshal(b, &back); err != nil {
		t.Fatalf("jsonv2.Unmarshal(b, &back): %v", err)
	}
	if want := []SplitTemplateEntry{{UserID: id}, {UserID: id, Value: 250}}; !reflect.DeepEqual(back, want) {
		t.Fatalf("back = %v, want %v", back, want)
	}
}
