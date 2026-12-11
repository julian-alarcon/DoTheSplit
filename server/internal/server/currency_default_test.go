package server_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestEmptyCurrencyUsesGroupDefault pins the AGENTS.md rule: currency is
// optional on the wire and an omitted one means the group's default_currency.
// Uses JPY so neither the EUR UI default nor a USD fallback can mask a bug.
// (Settlements carry no currency on the wire, so only expenses and recurring
// templates are covered.)
func TestEmptyCurrencyUsesGroupDefault(t *testing.T) {
	if testing.Short() {
		t.Skip("integration: needs Docker/testcontainers")
	}
	ts := setup(t)
	base := ts.srv.URL

	alice, aCookie := registerUser(t, base, "alice@test.dev", "passwordpassword", "Alice")
	bob, _ := registerUser(t, base, "bob@test.dev", "passwordpassword", "Bob")

	resp, group := request(t, "POST", base+"/v1/groups", map[string]any{
		"name": "Tokyo", "default_currency": "JPY",
	}, aCookie)
	require.Equal(t, http.StatusCreated, resp.StatusCode, group)
	require.Equal(t, "JPY", group["default_currency"])
	groupID := group["id"].(string)
	resp, _ = request(t, "POST", base+"/v1/groups/"+groupID+"/members", map[string]any{
		"email": "bob@test.dev",
	}, aCookie)
	require.Equal(t, http.StatusCreated, resp.StatusCode)

	splits := []map[string]any{{"user_id": alice["id"]}, {"user_id": bob["id"]}}

	// Expense without currency.
	resp, exp := request(t, "POST", base+"/v1/groups/"+groupID+"/expenses", map[string]any{
		"description": "Ramen", "amount_cents": 2400, "payer_id": alice["id"],
		"mode": "equal", "splits": splits,
	}, aCookie)
	require.Equal(t, http.StatusCreated, resp.StatusCode, exp)
	require.Equal(t, "JPY", exp["currency"])

	resp, got := request(t, "GET", base+"/v1/expenses/"+exp["id"].(string), nil, aCookie)
	require.Equal(t, http.StatusOK, resp.StatusCode, got)
	require.Equal(t, "JPY", got["currency"], "stored currency must be the group default")

	// Recurring template without currency, and the expense it materializes.
	resp, tmpl := request(t, "POST", base+"/v1/groups/"+groupID+"/recurring-expenses", map[string]any{
		"description": "Rent", "amount_cents": 100000, "payer_id": alice["id"],
		"mode": "equal", "splits": splits, "cadence": "monthly",
		"next_run_at": time.Now().Add(-time.Minute).UTC().Format(time.RFC3339),
	}, aCookie)
	require.Equal(t, http.StatusCreated, resp.StatusCode, tmpl)
	require.Equal(t, "JPY", tmpl["currency"])

	created, err := ts.recurringSvc.Tick(context.Background())
	require.NoError(t, err)
	require.Equal(t, 1, created)

	resp, items := requestList(t, "GET", base+"/v1/groups/"+groupID+"/expenses", nil, aCookie)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Len(t, items, 2)
	for _, it := range items {
		require.Equal(t, "JPY", it["currency"], "expense %v", it["description"])
	}
}
