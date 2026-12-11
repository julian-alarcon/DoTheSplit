package server_test

import (
	"context"
	"net/http"
	"testing"
	"time"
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
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", group, resp.StatusCode, http.StatusCreated)
	}
	if group["default_currency"] != "JPY" {
		t.Fatalf(`group["default_currency"] = %v, want %v`, group["default_currency"], "JPY")
	}
	groupID := group["id"].(string)
	resp, _ = request(t, "POST", base+"/v1/groups/"+groupID+"/members", map[string]any{
		"email": "bob@test.dev",
	}, aCookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
	}

	splits := []map[string]any{{"user_id": alice["id"]}, {"user_id": bob["id"]}}

	// Expense without currency.
	resp, exp := request(t, "POST", base+"/v1/groups/"+groupID+"/expenses", map[string]any{
		"description": "Ramen", "amount_cents": 2400, "payer_id": alice["id"],
		"mode": "equal", "splits": splits,
	}, aCookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", exp, resp.StatusCode, http.StatusCreated)
	}
	if exp["currency"] != "JPY" {
		t.Fatalf(`exp["currency"] = %v, want %v`, exp["currency"], "JPY")
	}

	resp, got := request(t, "GET", base+"/v1/expenses/"+exp["id"].(string), nil, aCookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", got, resp.StatusCode, http.StatusOK)
	}
	if got["currency"] != "JPY" {
		t.Fatalf(`stored currency must be the group default: got["currency"] = %v, want %v`, got["currency"], "JPY")
	}

	// Recurring template without currency, and the expense it materializes.
	resp, tmpl := request(t, "POST", base+"/v1/groups/"+groupID+"/recurring-expenses", map[string]any{
		"description": "Rent", "amount_cents": 100000, "payer_id": alice["id"],
		"mode": "equal", "splits": splits, "cadence": "monthly",
		"next_run_at": time.Now().Add(-time.Minute).UTC().Format(time.RFC3339),
	}, aCookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", tmpl, resp.StatusCode, http.StatusCreated)
	}
	if tmpl["currency"] != "JPY" {
		t.Fatalf(`tmpl["currency"] = %v, want %v`, tmpl["currency"], "JPY")
	}

	created, err := ts.recurringSvc.Tick(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if created != 1 {
		t.Fatalf("created = %v, want %v", created, 1)
	}

	resp, items := requestList(t, "GET", base+"/v1/groups/"+groupID+"/expenses", nil, aCookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	if len(items) != 2 {
		t.Fatalf("len(items) = %d, want %d", len(items), 2)
	}
	for _, it := range items {
		if it["currency"] != "JPY" {
			t.Fatalf(`expense %v: it["currency"] = %v, want %v`, it["description"], it["currency"], "JPY")
		}
	}
}
