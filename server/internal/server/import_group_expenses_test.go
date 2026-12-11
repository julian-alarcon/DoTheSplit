package server_test

import (
	"net/http"
	"reflect"
	"testing"
)

// TestImportGroupExpenses_RestoresCreatorAndTimestamp verifies the group-append
// importer honors the optional Created/CreatedBy columns: the appended expense
// is authored by the named member (Bob) with the original timestamp, even though
// Alice runs the import.
func TestImportGroupExpenses_RestoresCreatorAndTimestamp(t *testing.T) {
	if testing.Short() {
		t.Skip("integration: needs Docker/testcontainers")
	}
	ts := setup(t)
	base := ts.srv.URL

	_, aCookie := registerUser(t, base, "alice@test.dev", "passwordpassword", "Alice")
	_, _ = registerUser(t, base, "bob@test.dev", "passwordpassword", "Bob")

	resp, group := request(t, "POST", base+"/v1/groups", map[string]any{
		"name": "Trip", "default_currency": "EUR",
	}, aCookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", group, resp.StatusCode, http.StatusCreated)
	}
	groupID := group["id"].(string)
	resp, _ = request(t, "POST", base+"/v1/groups/"+groupID+"/members",
		map[string]any{"email": "bob@test.dev"}, aCookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
	}

	// CreatedBy names Bob and Created carries an explicit historical timestamp.
	csv := "Date,Description,Category,Cost,Currency,Payer,Notes,Created,CreatedBy\n" +
		"2026-06-01,Pizza,Food,42.00,EUR,Bob,,2026-06-01T19:31:07Z,Bob\n"
	body := map[string]any{"csv": csv, "dry_run": false}
	resp, out := request(t, "POST", base+"/v1/groups/"+groupID+"/imports/expenses", body, aCookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusCreated)
	}

	items, _ := activityItems(t, base, groupID, "", aCookie)
	if len(items) != 1 {
		t.Fatalf("len(items) = %d, want %d", len(items), 1)
	}
	ev := items[0].(map[string]any)
	if ev["action"] != "expense.created" {
		t.Fatalf(`ev["action"] = %v, want %v`, ev["action"], "expense.created")
	}
	if ev["actor"].(map[string]any)["display_name"] != "Bob" {
		t.Fatalf(`CreatedBy column must set the activity actor to the named member: ev["actor"].(map[string]any)["display_name"] = %v, want %v`, ev["actor"].(map[string]any)["display_name"], "Bob")
	}
	if got, want := truncSecond(t, ev["occurred_at"].(string)), truncSecond(t, "2026-06-01T19:31:07Z"); !reflect.DeepEqual(got, want) {
		t.Fatalf(`Created column must pin the event timestamp: truncSecond(t, ev["occurred_at"].(string)) = %v, want %v`, got, want)
	}
}

// TestImportGroupExpenses_EqualSplit drives the most common path: a
// 3-member group with no pinned default split. The importer should
// parse the CSV, fall back to equal splits across all members, and
// resolve payers by display name (case-insensitive). The minimal row
// (only Date/Description/Cost) and a row with an explicit Payer
// column must both land as expenses.
func TestImportGroupExpenses_EqualSplit(t *testing.T) {
	if testing.Short() {
		t.Skip("integration: needs Docker/testcontainers")
	}
	ts := setup(t)
	base := ts.srv.URL

	alice, aCookie := registerUser(t, base, "alice@test.dev", "passwordpassword", "Alice")
	_, _ = registerUser(t, base, "bob@test.dev", "passwordpassword", "Bob")
	_, _ = registerUser(t, base, "carol@test.dev", "passwordpassword", "Carol")

	resp, group := request(t, "POST", base+"/v1/groups", map[string]any{
		"name":             "Trip",
		"default_currency": "EUR",
	}, aCookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", group, resp.StatusCode, http.StatusCreated)
	}
	groupID := group["id"].(string)

	for _, email := range []string{"bob@test.dev", "carol@test.dev"} {
		resp, _ := request(t, "POST", base+"/v1/groups/"+groupID+"/members", map[string]any{
			"email": email,
		}, aCookie)
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
		}
	}

	csv := "Date,Description,Category,Cost,Currency,Payer,Notes\n" +
		"2026-06-01,Pizza,Food,42.00,EUR,Bob,Friday night\n" +
		"2026-06-02,Cab,,18.50,,,\n" +
		"2026-06-03,Beer,,9.00,,Eve,\n" // Eve unknown - skipped

	body := map[string]any{"csv": csv, "dry_run": true}
	resp, out := request(t, "POST", base+"/v1/groups/"+groupID+"/imports/expenses", body, aCookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusOK)
	}
	if got, ok := out["expense_count"].(float64); !ok || got != 2 {
		t.Fatalf(`out["expense_count"] = %v, want %v`, out["expense_count"], 2)
	}
	if got, ok := out["skipped_count"].(float64); !ok || got != 1 {
		t.Fatalf(`out["skipped_count"] = %v, want %v`, out["skipped_count"], 1)
	}

	body["dry_run"] = false
	resp, _ = request(t, "POST", base+"/v1/groups/"+groupID+"/imports/expenses", body, aCookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
	}

	resp, exps := requestList(t, "GET", base+"/v1/groups/"+groupID+"/expenses", nil, aCookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	if len(exps) != 2 {
		t.Fatalf("len(exps) = %d, want %d", len(exps), 2)
	}

	// Pizza row: payer is Bob (lookup by display name), splits equal across 3.
	var pizza, cab map[string]any
	for _, e := range exps {
		switch e["description"] {
		case "Pizza":
			pizza = e
		case "Cab":
			cab = e
		}
	}
	if pizza == nil {
		t.Fatalf("pizza = nil, want non-nil")
	}
	if cab == nil {
		t.Fatalf("cab = nil, want non-nil")
	}
	// Equal split across 3 members: 42.00 -> shares 1400/1400/1400 = 4200.
	splits, _ := pizza["splits"].([]any)
	if len(splits) != 3 {
		t.Fatalf("len(splits) = %d, want %d", len(splits), 3)
	}
	var sum int64
	for _, s := range splits {
		m := s.(map[string]any)
		v, ok := m["share_cents"].(float64)
		if !ok {
			t.Fatalf("ok = false, want true")
		}
		sum += int64(v)
	}
	if sum != 4200 {
		t.Fatalf("sum = %v, want %v", sum, 4200)
	}
	// Cab row: empty payer falls back to the importer (Alice). Currency
	// falls back to the group's default (EUR).
	if !reflect.DeepEqual(cab["payer_id"], alice["id"]) {
		t.Fatalf(`cab["payer_id"] = %v, want %v`, cab["payer_id"], alice["id"])
	}
	if cab["currency"] != "EUR" {
		t.Fatalf(`cab["currency"] = %v, want %v`, cab["currency"], "EUR")
	}
	// Pizza notes round-trip.
	if pizza["notes"] != "Friday night" {
		t.Fatalf(`pizza["notes"] = %v, want %v`, pizza["notes"], "Friday night")
	}
}

// TestImportGroupExpenses_PinnedDefaultSplit covers the 2-member
// percent-split path. Default split 70/30 must produce shares 70/30 of
// the row amount.
func TestImportGroupExpenses_PinnedDefaultSplit(t *testing.T) {
	if testing.Short() {
		t.Skip("integration: needs Docker/testcontainers")
	}
	ts := setup(t)
	base := ts.srv.URL

	alice, aCookie := registerUser(t, base, "alice@test.dev", "passwordpassword", "Alice")
	bob, _ := registerUser(t, base, "bob@test.dev", "passwordpassword", "Bob")

	resp, group := request(t, "POST", base+"/v1/groups", map[string]any{
		"name":             "Pair",
		"default_currency": "EUR",
	}, aCookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", group, resp.StatusCode, http.StatusCreated)
	}
	groupID := group["id"].(string)
	resp, _ = request(t, "POST", base+"/v1/groups/"+groupID+"/members", map[string]any{
		"email": "bob@test.dev",
	}, aCookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
	}

	// Pin a 70/30 default split.
	resp, _ = request(t, "PATCH", base+"/v1/groups/"+groupID, map[string]any{
		"default_split": []map[string]any{
			{"user_id": alice["id"], "basis_points": 7000},
			{"user_id": bob["id"], "basis_points": 3000},
		},
	}, aCookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}

	csv := "Date,Description,Category,Cost,Currency\n" +
		"2026-06-01,Rent,,100.00,EUR\n"
	body := map[string]any{"csv": csv, "dry_run": false}
	resp, _ = request(t, "POST", base+"/v1/groups/"+groupID+"/imports/expenses", body, aCookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
	}

	resp, exps := requestList(t, "GET", base+"/v1/groups/"+groupID+"/expenses", nil, aCookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	if len(exps) != 1 {
		t.Fatalf("len(exps) = %d, want %d", len(exps), 1)
	}
	splits, _ := exps[0]["splits"].([]any)
	if len(splits) != 2 {
		t.Fatalf("len(splits) = %d, want %d", len(splits), 2)
	}
	byUser := map[string]int64{}
	for _, s := range splits {
		m := s.(map[string]any)
		byUser[m["user_id"].(string)] = int64(m["share_cents"].(float64))
	}
	if byUser[alice["id"].(string)] != 7000 {
		t.Fatalf(`byUser[alice["id"].(string)] = %v, want %v`, byUser[alice["id"].(string)], 7000)
	}
	if byUser[bob["id"].(string)] != 3000 {
		t.Fatalf(`byUser[bob["id"].(string)] = %v, want %v`, byUser[bob["id"].(string)], 3000)
	}
}

// TestImportGroupExpenses_BadCSVHeader returns 400.
func TestImportGroupExpenses_BadCSVHeader(t *testing.T) {
	if testing.Short() {
		t.Skip("integration: needs Docker/testcontainers")
	}
	ts := setup(t)
	base := ts.srv.URL
	_, aCookie := registerUser(t, base, "alice@test.dev", "passwordpassword", "Alice")
	resp, group := request(t, "POST", base+"/v1/groups", map[string]any{
		"name": "G", "default_currency": "EUR",
	}, aCookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", group, resp.StatusCode, http.StatusCreated)
	}
	groupID := group["id"].(string)

	body := map[string]any{"csv": "nope,not,a,header\n"}
	resp, _ = request(t, "POST", base+"/v1/groups/"+groupID+"/imports/expenses", body, aCookie)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusBadRequest)
	}
}
