package server_test

import (
	"context"
	"net/http"
	"reflect"
	"testing"
	"time"
)

// activityItems fetches the activity feed and returns the raw items slice.
func activityItems(t *testing.T, base, groupID, query string, cookie *http.Cookie) ([]any, map[string]any) {
	t.Helper()
	url := base + "/v1/groups/" + groupID + "/activity"
	if query != "" {
		url += "?" + query
	}
	resp, body := request(t, "GET", url, nil, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", body, resp.StatusCode, http.StatusOK)
	}
	items, _ := body["items"].([]any)
	return items, body
}

// actionsOf maps the feed into the ordered list of action strings.
func actionsOf(items []any) []string {
	out := make([]string, 0, len(items))
	for _, raw := range items {
		out = append(out, raw.(map[string]any)["action"].(string))
	}
	return out
}

// TestActivityFeed exercises the group activity feed end-to-end: every event
// type is recorded with the correct actor, the deleted events keep the target
// description, a category change carries the new slug, no-op updates emit
// nothing, and a worker-generated expense is flagged recurring with no actor.
func TestActivityFeed(t *testing.T) {
	if testing.Short() {
		t.Skip("integration: needs Docker/testcontainers")
	}
	ts := setup(t)
	base := ts.srv.URL

	alice, cookieA := registerUser(t, base, "act-a@test.dev", "passwordpassword", "Alice")
	bob, cookieB := registerUser(t, base, "act-b@test.dev", "passwordpassword", "Bob")

	resp, group := request(t, "POST", base+"/v1/groups", map[string]any{
		"name": "Acts", "default_currency": "EUR",
	}, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", group, resp.StatusCode, http.StatusCreated)
	}
	groupID := group["id"].(string)
	resp, _ = request(t, "POST", base+"/v1/groups/"+groupID+"/members",
		map[string]any{"email": "act-b@test.dev"}, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
	}

	// Two categories so we can assert a category change carries the new slug.
	resp, cats := requestList(t, "GET", base+"/v1/categories", nil, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	var groceriesID, trainID, trainSlug string
	for _, c := range cats {
		switch c["slug"] {
		case "groceries":
			groceriesID = c["id"].(string)
		case "train":
			trainID = c["id"].(string)
			trainSlug = c["slug"].(string)
		}
	}
	if groceriesID == "" {
		t.Fatalf("groceriesID is empty, want non-empty")
	}
	if trainID == "" {
		t.Fatalf("trainID is empty, want non-empty")
	}

	// --- Expense lifecycle: create (A), update category (B), delete (A) ---
	resp, exp := request(t, "POST", base+"/v1/groups/"+groupID+"/expenses", map[string]any{
		"description":  "Groceries run",
		"amount_cents": 3000,
		"payer_id":     alice["id"],
		"category_id":  groceriesID,
		"mode":         "equal",
		"splits": []map[string]any{
			{"user_id": alice["id"]}, {"user_id": bob["id"]},
		},
	}, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", exp, resp.StatusCode, http.StatusCreated)
	}
	expenseID := exp["id"].(string)

	resp, _ = request(t, "PATCH", base+"/v1/expenses/"+expenseID, map[string]any{
		"category_id": trainID,
	}, cookieB)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}

	// No-op update: same description it already has -> must NOT emit an event.
	resp, _ = request(t, "PATCH", base+"/v1/expenses/"+expenseID, map[string]any{
		"description": "Groceries run",
	}, cookieB)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}

	resp, _ = request(t, "DELETE", base+"/v1/expenses/"+expenseID, nil, cookieA)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusNoContent)
	}

	// --- Settlement lifecycle: create (B), update (A), delete (B) ---
	resp, settle := request(t, "POST", base+"/v1/groups/"+groupID+"/settlements", map[string]any{
		"to_user_id":   alice["id"],
		"amount_cents": 1500,
		"note":         "payback",
	}, cookieB)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", settle, resp.StatusCode, http.StatusCreated)
	}
	settlementID := settle["id"].(string)

	resp, _ = request(t, "PATCH", base+"/v1/settlements/"+settlementID, map[string]any{
		"amount_cents": 1600,
	}, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}

	resp, _ = request(t, "DELETE", base+"/v1/settlements/"+settlementID, nil, cookieB)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusNoContent)
	}

	// --- The feed ---
	items, body := activityItems(t, base, groupID, "", cookieA)
	// 3 expense events + 3 settlement events; the no-op update emits nothing.
	if len(items) != 6 {
		t.Fatalf("expected exactly 6 events (no-op update must not count): len(items) = %d, want %d", len(items), 6)
	}

	// Newest first: settlement.deleted is the last action taken.
	got := actionsOf(items)
	if want := []string{
		"settlement.deleted",
		"settlement.updated",
		"settlement.created",
		"expense.deleted",
		"expense.updated",
		"expense.created",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got = %v, want %v", got, want)
	}

	// occurred_at strictly newest-first.
	var lastAt string
	for _, raw := range items {
		at := raw.(map[string]any)["occurred_at"].(string)
		if lastAt != "" {
			if at > lastAt {
				t.Fatalf("feed must be newest-first; %s after %s: at <= lastAt = false, want true", at, lastAt)
			}
		}
		lastAt = at
	}

	byAction := map[string]map[string]any{}
	for _, raw := range items {
		m := raw.(map[string]any)
		byAction[m["action"].(string)] = m
	}

	// expense.created: actor Alice, links to the expense, description intact.
	created := byAction["expense.created"]
	if created["target_kind"] != "expense" {
		t.Fatalf(`created["target_kind"] = %v, want %v`, created["target_kind"], "expense")
	}
	if created["target_id"] != expenseID {
		t.Fatalf(`created["target_id"] = %v, want %v`, created["target_id"], expenseID)
	}
	if created["description"] != "Groceries run" {
		t.Fatalf(`created["description"] = %v, want %v`, created["description"], "Groceries run")
	}
	if !reflect.DeepEqual(created["actor"].(map[string]any)["user_id"], alice["id"]) {
		t.Fatalf(`created["actor"].(map[string]any)["user_id"] = %v, want %v`, created["actor"].(map[string]any)["user_id"], alice["id"])
	}

	// expense.updated: actor Bob, new category slug surfaced.
	updated := byAction["expense.updated"]
	if !reflect.DeepEqual(updated["actor"].(map[string]any)["user_id"], bob["id"]) {
		t.Fatalf(`updated["actor"].(map[string]any)["user_id"] = %v, want %v`, updated["actor"].(map[string]any)["user_id"], bob["id"])
	}
	if updated["category_slug"] != trainSlug {
		t.Fatalf(`updated["category_slug"] = %v, want %v`, updated["category_slug"], trainSlug)
	}

	// expense.deleted: still resolves the (soft-deleted) description, actor Alice.
	deleted := byAction["expense.deleted"]
	if deleted["description"] != "Groceries run" {
		t.Fatalf(`deleted event must keep the description: deleted["description"] = %v, want %v`, deleted["description"], "Groceries run")
	}
	if !reflect.DeepEqual(deleted["actor"].(map[string]any)["user_id"], alice["id"]) {
		t.Fatalf(`deleted["actor"].(map[string]any)["user_id"] = %v, want %v`, deleted["actor"].(map[string]any)["user_id"], alice["id"])
	}

	// settlement.created: actor Bob, note becomes the description, from/to
	// surfaced so the feed can render "Bob paid Alice".
	sCreated := byAction["settlement.created"]
	if sCreated["target_kind"] != "settlement" {
		t.Fatalf(`sCreated["target_kind"] = %v, want %v`, sCreated["target_kind"], "settlement")
	}
	if sCreated["description"] != "payback" {
		t.Fatalf(`sCreated["description"] = %v, want %v`, sCreated["description"], "payback")
	}
	if !reflect.DeepEqual(sCreated["actor"].(map[string]any)["user_id"], bob["id"]) {
		t.Fatalf(`sCreated["actor"].(map[string]any)["user_id"] = %v, want %v`, sCreated["actor"].(map[string]any)["user_id"], bob["id"])
	}
	if !reflect.DeepEqual(sCreated["from_user_id"], bob["id"]) {
		t.Fatalf(`sCreated["from_user_id"] = %v, want %v`, sCreated["from_user_id"], bob["id"])
	}
	if !reflect.DeepEqual(sCreated["to_user_id"], alice["id"]) {
		t.Fatalf(`sCreated["to_user_id"] = %v, want %v`, sCreated["to_user_id"], alice["id"])
	}

	// settlement.updated: actor Alice.
	if !reflect.DeepEqual(byAction["settlement.updated"]["actor"].(map[string]any)["user_id"], alice["id"]) {
		t.Fatalf(`byAction["settlement.updated"]["actor"].(map[string]any)["user_id"] = %v, want %v`, byAction["settlement.updated"]["actor"].(map[string]any)["user_id"], alice["id"])
	}
	// settlement.deleted: still resolves, actor Bob.
	if !reflect.DeepEqual(byAction["settlement.deleted"]["actor"].(map[string]any)["user_id"], bob["id"]) {
		t.Fatalf(`byAction["settlement.deleted"]["actor"].(map[string]any)["user_id"] = %v, want %v`, byAction["settlement.deleted"]["actor"].(map[string]any)["user_id"], bob["id"])
	}

	if body["next_cursor"] != nil {
		t.Fatalf(`six items fit in one default page: body["next_cursor"] = %v, want nil`, body["next_cursor"])
	}
}

// TestActivityRecurringAndPagination covers the worker-generated recurring
// flag (actor omitted, recurring=true) and cursor pagination with limit=1,
// plus the bad-cursor and non-member rejections.
func TestActivityRecurringAndPagination(t *testing.T) {
	if testing.Short() {
		t.Skip("integration: needs Docker/testcontainers")
	}
	ts := setup(t)
	base := ts.srv.URL

	alice, cookieA := registerUser(t, base, "actr-a@test.dev", "passwordpassword", "Alice")
	bob, _ := registerUser(t, base, "actr-b@test.dev", "passwordpassword", "Bob")

	resp, group := request(t, "POST", base+"/v1/groups", map[string]any{
		"name": "Recur", "default_currency": "EUR",
	}, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", group, resp.StatusCode, http.StatusCreated)
	}
	groupID := group["id"].(string)
	resp, _ = request(t, "POST", base+"/v1/groups/"+groupID+"/members",
		map[string]any{"email": "actr-b@test.dev"}, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
	}

	resp, cats := requestList(t, "GET", base+"/v1/categories", nil, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	categoryID := cats[0]["id"].(string)

	// A recurring template due in the past, then run the worker tick.
	dueAt := time.Now().Add(-30 * time.Second).UTC()
	resp, tmpl := request(t, "POST", base+"/v1/groups/"+groupID+"/recurring-expenses", map[string]any{
		"payer_id":     alice["id"],
		"category_id":  categoryID,
		"amount_cents": 1000,
		"currency":     "EUR",
		"description":  "Rent",
		"mode":         "equal",
		"splits": []map[string]any{
			{"user_id": alice["id"]}, {"user_id": bob["id"]},
		},
		"cadence":     "monthly",
		"next_run_at": dueAt.Format(time.RFC3339),
	}, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", tmpl, resp.StatusCode, http.StatusCreated)
	}

	created, err := ts.recurringSvc.Tick(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if created != 1 {
		t.Fatalf("created = %v, want %v", created, 1)
	}

	items, _ := activityItems(t, base, groupID, "", cookieA)
	if len(items) != 1 {
		t.Fatalf("the materialized expense is the only activity event: len(items) = %d, want %d", len(items), 1)
	}
	ev := items[0].(map[string]any)
	if ev["action"] != "expense.created" {
		t.Fatalf(`ev["action"] = %v, want %v`, ev["action"], "expense.created")
	}
	if ev["recurring"] != true {
		t.Fatalf(`worker-generated expense must be flagged recurring: ev["recurring"] = %v, want %v`, ev["recurring"], true)
	}
	if ev["actor"] != nil {
		t.Fatalf(`worker rows have no actor: ev["actor"] = %v, want nil`, ev["actor"])
	}
	if ev["description"] != "Rent" {
		t.Fatalf(`ev["description"] = %v, want %v`, ev["description"], "Rent")
	}

	// Add two manual expenses so there are 3 events to paginate.
	for range 2 {
		resp, _ = request(t, "POST", base+"/v1/groups/"+groupID+"/expenses", map[string]any{
			"description":  "Manual",
			"amount_cents": 500,
			"payer_id":     alice["id"],
			"mode":         "equal",
			"splits":       []map[string]any{{"user_id": alice["id"]}, {"user_id": bob["id"]}},
		}, cookieA)
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
		}
	}

	// Paginate one at a time and assert no overlap, draining all 3.
	seen := map[string]bool{}
	cursor := ""
	for page := range 3 {
		q := "limit=1"
		if cursor != "" {
			q += "&cursor=" + cursor
		}
		pageItems, body := activityItems(t, base, groupID, q, cookieA)
		if len(pageItems) != 1 {
			t.Fatalf("len(pageItems) = %d, want %d", len(pageItems), 1)
		}
		id := pageItems[0].(map[string]any)["id"].(string)
		if seen[id] {
			t.Fatalf("duplicate event across pages: seen[id] = true, want false")
		}
		seen[id] = true
		if page < 2 {
			if body["next_cursor"] == nil {
				t.Fatalf(`body["next_cursor"] = nil, want non-nil`)
			}
			cursor = body["next_cursor"].(string)
		} else {
			if body["next_cursor"] != nil {
				t.Fatalf(`last page has no next_cursor: body["next_cursor"] = %v, want nil`, body["next_cursor"])
			}
		}
	}
	if len(seen) != 3 {
		t.Fatalf("len(seen) = %d, want %d", len(seen), 3)
	}

	// Bad cursor → 400.
	resp, _ = request(t, "GET", base+"/v1/groups/"+groupID+"/activity?cursor=not-a-cursor", nil, cookieA)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusBadRequest)
	}

	// Non-member → 403.
	_, cookieC := registerUser(t, base, "actr-c@test.dev", "passwordpassword", "Carol")
	resp, _ = request(t, "GET", base+"/v1/groups/"+groupID+"/activity", nil, cookieC)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusForbidden)
	}
}
