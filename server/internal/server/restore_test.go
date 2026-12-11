package server_test

import (
	"net/http"
	"reflect"
	"testing"
)

// TestRestoreExpenseAndSettlement covers the soft-delete restore lifecycle:
//   - GET of a deleted item now returns 200 with deleted_at set (no longer 404),
//   - POST .../restore brings it back (200, deleted_at null) and it reappears in
//     the group listing,
//   - restoring an already-active item is a 409 conflict,
//   - the activity feed records the *.restored events with the acting user.
func TestRestoreExpenseAndSettlement(t *testing.T) {
	if testing.Short() {
		t.Skip("integration: needs Docker/testcontainers")
	}
	ts := setup(t)
	base := ts.srv.URL

	alice, cookieA := registerUser(t, base, "rest-a@test.dev", "passwordpassword", "Alice")
	bob, cookieB := registerUser(t, base, "rest-b@test.dev", "passwordpassword", "Bob")

	resp, group := request(t, "POST", base+"/v1/groups", map[string]any{
		"name": "Restore", "defaultCurrency": "EUR",
	}, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", group, resp.StatusCode, http.StatusCreated)
	}
	groupID := group["id"].(string)
	resp, _ = request(t, "POST", base+"/v1/groups/"+groupID+"/members",
		map[string]any{"email": "rest-b@test.dev"}, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
	}

	resp, cats := requestList(t, "GET", base+"/v1/categories", nil, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	categoryID := cats[0]["id"].(string)

	// --- Expense: create, delete, restore ---
	resp, exp := request(t, "POST", base+"/v1/groups/"+groupID+"/expenses", map[string]any{
		"description": "Dinner",
		"amountCents": 2000,
		"payerId":     alice["id"],
		"categoryId":  categoryID,
		"mode":        "equal",
		"splits":      []map[string]any{{"userId": alice["id"]}, {"userId": bob["id"]}},
	}, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", exp, resp.StatusCode, http.StatusCreated)
	}
	expenseID := exp["id"].(string)

	// Restoring an active expense is a conflict.
	resp, _ = request(t, "POST", base+"/v1/expenses/"+expenseID+"/restore", nil, cookieA)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusConflict)
	}

	resp, _ = request(t, "DELETE", base+"/v1/expenses/"+expenseID, nil, cookieA)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusNoContent)
	}

	// GET a deleted expense now succeeds and surfaces deleted_at.
	resp, deletedExp := request(t, "GET", base+"/v1/expenses/"+expenseID, nil, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", deletedExp, resp.StatusCode, http.StatusOK)
	}
	if got, _ := deletedExp["deletedAt"].(string); got == "" {
		t.Fatalf(`deleted expense must expose deleted_at: deletedExp["deletedAt"] = %v, want a non-empty string`, deletedExp["deletedAt"])
	}

	// It is filtered out of the active group listing.
	resp, listed := requestList(t, "GET", base+"/v1/groups/"+groupID+"/expenses", nil, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	if len(listed) != 0 {
		t.Fatalf("deleted expense must not appear in the active listing: listed = %v, want empty", listed)
	}

	// Restore (by Bob, any member) → 200, deleted_at cleared.
	resp, restoredExp := request(t, "POST", base+"/v1/expenses/"+expenseID+"/restore", nil, cookieB)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", restoredExp, resp.StatusCode, http.StatusOK)
	}
	if restoredExp["deletedAt"] != nil {
		t.Fatalf(`restored expense must have null deleted_at: restoredExp["deletedAt"] = %v, want nil`, restoredExp["deletedAt"])
	}

	resp, listed = requestList(t, "GET", base+"/v1/groups/"+groupID+"/expenses", nil, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	if len(listed) != 1 {
		t.Fatalf("restored expense reappears in the active listing: len(listed) = %d, want %d", len(listed), 1)
	}

	// --- Settlement: create, delete, restore ---
	resp, settle := request(t, "POST", base+"/v1/groups/"+groupID+"/settlements", map[string]any{
		"toUserId":    alice["id"],
		"amountCents": 1500,
		"note":        "payback",
	}, cookieB)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", settle, resp.StatusCode, http.StatusCreated)
	}
	settlementID := settle["id"].(string)

	resp, _ = request(t, "DELETE", base+"/v1/settlements/"+settlementID, nil, cookieB)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusNoContent)
	}

	resp, deletedSt := request(t, "GET", base+"/v1/settlements/"+settlementID, nil, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", deletedSt, resp.StatusCode, http.StatusOK)
	}
	if got, _ := deletedSt["deletedAt"].(string); got == "" {
		t.Fatalf(`deleted settlement must expose deleted_at: deletedSt["deletedAt"] = %v, want a non-empty string`, deletedSt["deletedAt"])
	}

	resp, restoredSt := request(t, "POST", base+"/v1/settlements/"+settlementID+"/restore", nil, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", restoredSt, resp.StatusCode, http.StatusOK)
	}
	if restoredSt["deletedAt"] != nil {
		t.Fatalf(`restored settlement must have null deleted_at: restoredSt["deletedAt"] = %v, want nil`, restoredSt["deletedAt"])
	}

	// Restoring it again is a conflict.
	resp, _ = request(t, "POST", base+"/v1/settlements/"+settlementID+"/restore", nil, cookieA)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusConflict)
	}

	// --- Activity feed records both restore events with the actor ---
	items, _ := activityItems(t, base, groupID, "", cookieA)
	byAction := map[string]map[string]any{}
	for _, raw := range items {
		m := raw.(map[string]any)
		byAction[m["action"].(string)] = m
	}

	expRestored := byAction["expense.restored"]
	if expRestored == nil {
		t.Fatalf("expense.restored event must be recorded: expRestored = nil, want non-nil")
	}
	if expRestored["description"] != "Dinner" {
		t.Fatalf(`expRestored["description"] = %v, want %v`, expRestored["description"], "Dinner")
	}
	if !reflect.DeepEqual(expRestored["actor"].(map[string]any)["userId"], bob["id"]) {
		t.Fatalf(`expRestored["actor"].(map[string]any)["userId"] = %v, want %v`, expRestored["actor"].(map[string]any)["userId"], bob["id"])
	}

	stRestored := byAction["settlement.restored"]
	if stRestored == nil {
		t.Fatalf("settlement.restored event must be recorded: stRestored = nil, want non-nil")
	}
	if !reflect.DeepEqual(stRestored["actor"].(map[string]any)["userId"], alice["id"]) {
		t.Fatalf(`stRestored["actor"].(map[string]any)["userId"] = %v, want %v`, stRestored["actor"].(map[string]any)["userId"], alice["id"])
	}
}
