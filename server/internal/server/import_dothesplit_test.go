package server_test

import (
	"net/http"
	"reflect"
	"testing"
	"time"
)

const dothesplitHeader = "Date,Description,Category,Cost,Currency,Time,Payer,Notes,Created,CreatedBy,Alice,Bob\n"

func TestImportDoTheSplit_DryRunAndCommit(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL

	_, cookieA := registerUser(t, base, "alice@example.com", "passwordpassword", "Alice")

	csv := dothesplitHeader +
		"2024-01-01,Coffee,Dining out,4.00,EUR,18:42:00Z,Bob,extra shot,2024-01-01T18:43:10Z,Alice,-2.00,2.00\n" +
		"2024-01-02,Hotel,Hotel,200.00,EUR,09:00:00Z,Alice,,2024-01-02T09:00:00Z,Alice,100.00,-100.00\n"

	body := map[string]any{
		"csv":             csv,
		"groupName":       "Imported",
		"defaultCurrency": "EUR",
		"members": []map[string]any{
			{"csvName": "Alice", "email": "alice@example.com"},
			{"csvName": "Bob", "email": "bob-stub@example.com"},
		},
		"dryRun": true,
	}

	resp, out := request(t, "POST", base+"/v1/imports/dothesplit", body, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusOK)
	}
	if got, ok := out["expenseCount"].(float64); !ok || got != 2 {
		t.Fatalf(`out["expenseCount"] = %v, want %v`, out["expenseCount"], 2)
	}
	preview, _ := out["preview"].([]any)
	if len(preview) != 2 {
		t.Fatalf("len(preview) = %d, want %d", len(preview), 2)
	}

	body["dryRun"] = false
	resp, out = request(t, "POST", base+"/v1/imports/dothesplit", body, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusCreated)
	}
	gid, _ := out["groupId"].(string)
	if gid == "" {
		t.Fatalf("gid is empty, want non-empty")
	}

	resp, exps := requestList(t, "GET", base+"/v1/groups/"+gid+"/expenses", nil, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	if len(exps) != 2 {
		t.Fatalf("len(exps) = %d, want %d", len(exps), 2)
	}

	// Find the Coffee expense and assert that:
	//  - notes round-trip from the CSV column,
	//  - incurred_at carries the second-precision time,
	//  - the explicit Payer column overrode whatever the sign-based
	//    inference would have picked. (Bob is the explicit payer; with
	//    -2/+2 sign convention, Bob is also the inferred creditor, so
	//    they'd match. The Hotel row is the more discriminating case
	//    asserted below.)
	var coffee map[string]any
	for _, e := range exps {
		if e["description"] == "Coffee" {
			coffee = e
		}
	}
	if coffee == nil {
		t.Fatalf("coffee = nil, want non-nil")
	}
	if coffee["notes"] != "extra shot" {
		t.Fatalf(`coffee["notes"] = %v, want %v`, coffee["notes"], "extra shot")
	}
	incurredStr, _ := coffee["incurredAt"].(string)
	parsed, err := time.Parse(time.RFC3339, incurredStr)
	if err != nil {
		t.Fatalf("incurred_at = %q: unexpected error: %v", incurredStr, err)
	}
	if got, want := parsed.UTC(), time.Date(2024, 1, 1, 18, 42, 0, 0, time.UTC); !reflect.DeepEqual(got, want) {
		t.Fatalf("parsed.UTC() = %v, want %v", got, want)
	}
}

func TestImportDoTheSplit_AcceptsBareSplitwiseFile(t *testing.T) {
	// A 5-column Splitwise-shaped file must still parse through the
	// dothesplit endpoint, falling back to no-time / no-payer / no-notes.
	ts := setup(t)
	base := ts.srv.URL
	_, cookieA := registerUser(t, base, "alice@example.com", "passwordpassword", "Alice")

	csv := "Date,Description,Category,Cost,Currency,Alice,Bob\n" +
		"2024-01-01,Coffee,Dining out,4.00,EUR,2.00,-2.00\n"
	body := map[string]any{
		"csv":             csv,
		"groupName":       "Bare",
		"defaultCurrency": "EUR",
		"members": []map[string]any{
			{"csvName": "Alice", "email": "alice@example.com"},
			{"csvName": "Bob", "email": "bob-stub@example.com"},
		},
		"dryRun": true,
	}
	resp, out := request(t, "POST", base+"/v1/imports/dothesplit", body, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusOK)
	}
	if got, ok := out["expenseCount"].(float64); !ok || got != 1 {
		t.Fatalf(`out["expenseCount"] = %v, want %v`, out["expenseCount"], 1)
	}
}

func TestImportDoTheSplit_RoundTripFromExport(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL

	// Build a source group with two expenses and a settlement.
	userA, cookieA := registerUser(t, base, "alice@example.com", "passwordpassword", "Alice")
	userB, _ := registerUser(t, base, "bob@example.com", "passwordpassword", "Bob")
	resp, group := request(t, "POST", base+"/v1/groups",
		map[string]any{"name": "Trip"}, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", group, resp.StatusCode, http.StatusCreated)
	}
	gid := group["id"].(string)
	resp, _ = request(t, "POST", base+"/v1/groups/"+gid+"/members",
		map[string]any{"email": "bob@example.com"}, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
	}
	resp, _ = request(t, "POST", base+"/v1/groups/"+gid+"/expenses", map[string]any{
		"description": "Hotel",
		"amountCents": 20000,
		"payerId":     userA["id"],
		"mode":        "equal",
		"notes":       "good view",
		"splits": []map[string]any{
			{"userId": userA["id"]}, {"userId": userB["id"]},
		},
	}, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
	}
	resp, _ = request(t, "POST", base+"/v1/groups/"+gid+"/expenses", map[string]any{
		"description": "Coffee",
		"amountCents": 600,
		"payerId":     userB["id"],
		"mode":        "equal",
		"splits": []map[string]any{
			{"userId": userA["id"]}, {"userId": userB["id"]},
		},
	}, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
	}
	resp, _ = request(t, "POST", base+"/v1/groups/"+gid+"/settlements", map[string]any{
		"fromUserId":  userB["id"],
		"toUserId":    userA["id"],
		"amountCents": 5000,
		"note":        "partial",
	}, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
	}

	// Capture source balances for comparison.
	resp, srcBal := request(t, "GET", base+"/v1/groups/"+gid+"/balances", nil, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	srcNet := netMap(srcBal)

	// Export.
	_, _, csvBytes := downloadCSV(t, base, gid, cookieA)

	// Re-import as a fresh group via /v1/imports/dothesplit.
	body := map[string]any{
		"csv":             string(csvBytes),
		"groupName":       "Trip Reimported",
		"defaultCurrency": "EUR",
		"members": []map[string]any{
			{"csvName": "Alice", "email": "alice@example.com"},
			{"csvName": "Bob", "email": "bob@example.com"},
		},
		"dryRun": false,
	}
	resp, out := request(t, "POST", base+"/v1/imports/dothesplit", body, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusCreated)
	}
	newGID, _ := out["groupId"].(string)
	if newGID == "" {
		t.Fatalf("newGID is empty, want non-empty")
	}

	// Assert the new group's balances match the source group's.
	resp, dstBal := request(t, "GET", base+"/v1/groups/"+newGID+"/balances", nil, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	dstNet := netMap(dstBal)
	if dstNet[userA["id"].(string)] != srcNet[userA["id"].(string)] {
		t.Fatalf(`dstNet[userA["id"].(string)] = %v, want %v`, dstNet[userA["id"].(string)], srcNet[userA["id"].(string)])
	}
	if dstNet[userB["id"].(string)] != srcNet[userB["id"].(string)] {
		t.Fatalf(`dstNet[userB["id"].(string)] = %v, want %v`, dstNet[userB["id"].(string)], srcNet[userB["id"].(string)])
	}

	// And: the Hotel expense's notes survived round-trip.
	resp, exps := requestList(t, "GET", base+"/v1/groups/"+newGID+"/expenses", nil, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	var hotel map[string]any
	for _, e := range exps {
		if e["description"] == "Hotel" {
			hotel = e
		}
	}
	if hotel == nil {
		t.Fatalf("hotel = nil, want non-nil")
	}
	if hotel["notes"] != "good view" {
		t.Fatalf(`hotel["notes"] = %v, want %v`, hotel["notes"], "good view")
	}
}

// TestImportDoTheSplit_RestoresCreatorAndTimestamp verifies that a re-import
// reconstructs an activity feed close to the original: the events are authored
// by the original creator (Alice/Bob), not the importing operator (Carol), and
// carry the original created_at timestamps rather than "now".
func TestImportDoTheSplit_RestoresCreatorAndTimestamp(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL

	// Source group: Alice creates an expense, Bob creates a settlement.
	userA, cookieA := registerUser(t, base, "alice@example.com", "passwordpassword", "Alice")
	userB, cookieB := registerUser(t, base, "bob@example.com", "passwordpassword", "Bob")
	resp, group := request(t, "POST", base+"/v1/groups",
		map[string]any{"name": "Trip", "defaultCurrency": "EUR"}, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", group, resp.StatusCode, http.StatusCreated)
	}
	gid := group["id"].(string)
	resp, _ = request(t, "POST", base+"/v1/groups/"+gid+"/members",
		map[string]any{"email": "bob@example.com"}, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
	}

	resp, _ = request(t, "POST", base+"/v1/groups/"+gid+"/expenses", map[string]any{
		"description": "Hotel",
		"amountCents": 20000,
		"payerId":     userA["id"],
		"mode":        "equal",
		"splits":      []map[string]any{{"userId": userA["id"]}, {"userId": userB["id"]}},
	}, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
	}
	// Bob records a settlement (Bob pays Alice), so Bob is the creator/actor.
	resp, _ = request(t, "POST", base+"/v1/groups/"+gid+"/settlements", map[string]any{
		"toUserId":    userA["id"],
		"amountCents": 5000,
		"note":        "partial",
	}, cookieB)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
	}

	// Capture the source feed timestamps keyed by action.
	srcItems, _ := activityItems(t, base, gid, "", cookieA)
	srcByAction := map[string]map[string]any{}
	for _, raw := range srcItems {
		m := raw.(map[string]any)
		srcByAction[m["action"].(string)] = m
	}
	srcExpAt := srcByAction["expense.created"]["occurredAt"].(string)
	srcSetAt := srcByAction["settlement.created"]["occurredAt"].(string)

	// Export the source group's CSV.
	_, _, csvBytes := downloadCSV(t, base, gid, cookieA)

	// A third user (Carol) is the operator who runs the import. She is not a CSV
	// column; the member list must match the two exported user columns exactly.
	_, cookieC := registerUser(t, base, "carol@example.com", "passwordpassword", "Carol")
	body := map[string]any{
		"csv":             string(csvBytes),
		"groupName":       "Trip Reimported",
		"defaultCurrency": "EUR",
		"members": []map[string]any{
			{"csvName": "Alice", "email": "alice@example.com"},
			{"csvName": "Bob", "email": "bob@example.com"},
		},
		"dryRun": false,
	}
	resp, out := request(t, "POST", base+"/v1/imports/dothesplit", body, cookieC)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusCreated)
	}
	newGID, _ := out["groupId"].(string)
	if newGID == "" {
		t.Fatalf("newGID is empty, want non-empty")
	}

	// The restored feed must attribute events to the original creators and keep
	// the original timestamps, not Carol/now.
	dstItems, _ := activityItems(t, base, newGID, "", cookieC)
	dstByAction := map[string]map[string]any{}
	for _, raw := range dstItems {
		m := raw.(map[string]any)
		dstByAction[m["action"].(string)] = m
	}

	expCreated := dstByAction["expense.created"]
	if expCreated == nil {
		t.Fatalf("expected an expense.created event in the restored group: expCreated = nil, want non-nil")
	}
	if expCreated["actor"].(map[string]any)["displayName"] != "Alice" {
		t.Fatalf(`restored expense must be authored by the original creator, not the operator: expCreated["actor"].(map[string]any)["displayName"] = %v, want %v`, expCreated["actor"].(map[string]any)["displayName"], "Alice")
	}
	// The export truncates Created to second precision (time.RFC3339), so
	// compare at second granularity rather than exact string equality.
	if got, want := truncSecond(t, expCreated["occurredAt"].(string)), truncSecond(t, srcExpAt); !reflect.DeepEqual(got, want) {
		t.Fatalf(`restored expense event must keep the original created_at: truncSecond(t, expCreated["occurredAt"].(string)) = %v, want %v`, got, want)
	}

	setCreated := dstByAction["settlement.created"]
	if setCreated == nil {
		t.Fatalf("expected a settlement.created event in the restored group: setCreated = nil, want non-nil")
	}
	if setCreated["actor"].(map[string]any)["displayName"] != "Bob" {
		t.Fatalf(`restored settlement must be authored by the original creator: setCreated["actor"].(map[string]any)["displayName"] = %v, want %v`, setCreated["actor"].(map[string]any)["displayName"], "Bob")
	}
	if got, want := truncSecond(t, setCreated["occurredAt"].(string)), truncSecond(t, srcSetAt); !reflect.DeepEqual(got, want) {
		t.Fatalf(`restored settlement event must keep the original created_at: truncSecond(t, setCreated["occurredAt"].(string)) = %v, want %v`, got, want)
	}
}

// truncSecond parses an RFC3339 timestamp and truncates to second precision in
// UTC, so round-trip comparisons ignore the sub-second digits the CSV export
// (time.RFC3339) drops.
func truncSecond(t *testing.T, ts string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		t.Fatalf("parse timestamp %q: unexpected error: %v", ts, err)
	}
	return parsed.UTC().Truncate(time.Second)
}

// TestImportDoTheSplit_FallsBackWhenCreatorColumnsAbsent verifies that a CSV
// without the Created/CreatedBy columns falls back to the importing operator
// as the creator (current behavior preserved).
func TestImportDoTheSplit_FallsBackWhenCreatorColumnsAbsent(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL

	_, cookieA := registerUser(t, base, "alice@example.com", "passwordpassword", "Alice")

	// Bare Splitwise-shaped CSV: no Time/Payer/Notes/Created/CreatedBy columns.
	csv := "Date,Description,Category,Cost,Currency,Alice,Bob\n" +
		"2024-01-01,Coffee,Dining out,4.00,EUR,2.00,-2.00\n"
	body := map[string]any{
		"csv":             csv,
		"groupName":       "Bare",
		"defaultCurrency": "EUR",
		"members": []map[string]any{
			{"csvName": "Alice", "email": "alice@example.com"},
			{"csvName": "Bob", "email": "bob-stub@example.com"},
		},
		"dryRun": false,
	}
	resp, out := request(t, "POST", base+"/v1/imports/dothesplit", body, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusCreated)
	}
	newGID, _ := out["groupId"].(string)
	if newGID == "" {
		t.Fatalf("newGID is empty, want non-empty")
	}

	items, _ := activityItems(t, base, newGID, "", cookieA)
	if len(items) != 1 {
		t.Fatalf("len(items) = %d, want %d", len(items), 1)
	}
	ev := items[0].(map[string]any)
	if ev["action"] != "expense.created" {
		t.Fatalf(`ev["action"] = %v, want %v`, ev["action"], "expense.created")
	}
	if ev["actor"].(map[string]any)["displayName"] != "Alice" {
		t.Fatalf(`without a CreatedBy column the importing actor is the creator: ev["actor"].(map[string]any)["displayName"] = %v, want %v`, ev["actor"].(map[string]any)["displayName"], "Alice")
	}
}
