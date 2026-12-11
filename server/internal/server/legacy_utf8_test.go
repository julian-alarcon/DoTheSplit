package server_test

import (
	"context"
	"net/http"
	"testing"
)

// TestLegacyInvalidUTF8Description covers rows written before strict input:
// a description with invalid UTF-8 (possible on SQLite, e.g. via CSV
// import) must still render and be editable, not turn into a 500.
func TestLegacyInvalidUTF8Description(t *testing.T) {
	if testDBDriver() != "sqlite" {
		t.Skip("Postgres rejects invalid UTF-8 in TEXT, so such rows can't exist")
	}
	ts := setup(t)
	base := ts.srv.URL
	alice, aCookie := registerUser(t, base, "alice@test.dev", "passwordpassword", "Alice")
	resp, group := request(t, "POST", base+"/v1/groups", map[string]any{"name": "Legacy", "default_currency": "EUR"}, aCookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", group, resp.StatusCode, http.StatusCreated)
	}
	groupID := group["id"].(string)
	resp, exp := request(t, "POST", base+"/v1/groups/"+groupID+"/expenses", map[string]any{
		"description": "Caf", "amount_cents": 500, "payer_id": alice["id"],
		"mode": "equal", "splits": []map[string]any{{"user_id": alice["id"]}},
	}, aCookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", exp, resp.StatusCode, http.StatusCreated)
	}
	expenseID := exp["id"].(string)
	if err := ts.raw().SetExpenseDescription(context.Background(), expenseID, "Caf\xe9"); err != nil {
		t.Fatalf("ts.raw(...).SetExpenseDescription: %v", err)
	}

	// Reads replace the bad byte instead of failing.
	resp, got := request(t, "GET", base+"/v1/expenses/"+expenseID, nil, aCookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", got, resp.StatusCode, http.StatusOK)
	}
	if got["description"] != "Caf�" {
		t.Fatalf(`got["description"] = %v, want %v`, got["description"], "Caf�")
	}

	// Editing it (revision + activity rows) and listing activity still work.
	resp, got = request(t, "PATCH", base+"/v1/expenses/"+expenseID, map[string]any{"description": "Café"}, aCookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", got, resp.StatusCode, http.StatusOK)
	}
	resp, _ = request(t, "GET", base+"/v1/groups/"+groupID+"/activity", nil, aCookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
}
