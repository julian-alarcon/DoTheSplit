package repo

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/julian-alarcon/dothesplit/server/internal/jsonx"
)

// TestSplitTemplateStoredShape pins recurring_expenses.split_template: a zero
// value is omitted (omitzero) and existing rows still decode.
func TestSplitTemplateStoredShape(t *testing.T) {
	id := uuid.MustParse("00000000-0000-0000-0000-0000000000aa")
	b, err := jsonx.Marshal([]SplitTemplateEntry{{UserID: id}, {UserID: id, Value: 250}})
	require.NoError(t, err)
	require.Equal(t,
		`[{"user_id":"00000000-0000-0000-0000-0000000000aa"},{"user_id":"00000000-0000-0000-0000-0000000000aa","value":250}]`,
		string(b))

	var back []SplitTemplateEntry
	require.NoError(t, jsonx.Unmarshal(b, &back))
	require.Equal(t, []SplitTemplateEntry{{UserID: id}, {UserID: id, Value: 250}}, back)
}
