package server_test

import (
	"net/http"
	"reflect"
	"strings"
	"testing"
)

const splitwiseHeader = "Date,Description,Category,Cost,Currency,Alice,Bob\n"

func TestImportSplitwise_DryRunAndCommit(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL

	// Alice is the caller; Bob will be created as a stub during import.
	_, cookieA := registerUser(t, base, "alice@example.com", "passwordpassword", "Alice")

	csv := splitwiseHeader +
		"2024-01-01,Coffee,Dining out,4.00,EUR,-2.00,2.00\n" + // Bob paid (Bob creditor: positive)
		"2024-01-02,Hotel,Hotel,200.00,EUR,100.00,-100.00\n" + // Alice paid
		"2024-01-03,Cat litter,Pets,10.00,EUR,-5.00,5.00\n" + // Bob paid
		"2024-01-04,Bad row,General,10.00,EUR,5.00,5.00\n" + // same sign — skipped downstream
		",Total balance, , ,EUR,93.00,-93.00\n"

	body := map[string]any{
		"csv":              csv,
		"group_name":       "Prost",
		"default_currency": "EUR",
		"members": []map[string]any{
			{"csv_name": "Alice", "email": "alice@example.com"},
			{"csv_name": "Bob", "email": "bob-stub@example.com"},
		},
		"dry_run": true,
	}

	// --- Dry run ---
	resp, out := request(t, "POST", base+"/v1/imports/splitwise", body, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusOK)
	}
	if out["group_name"] != "Prost" {
		t.Fatalf(`out["group_name"] = %v, want %v`, out["group_name"], "Prost")
	}
	if out["default_currency"] != "EUR" {
		t.Fatalf(`out["default_currency"] = %v, want %v`, out["default_currency"], "EUR")
	}
	if got, ok := out["expense_count"].(float64); !ok || got != 3 {
		t.Fatalf(`out["expense_count"] = %v, want %v`, out["expense_count"], 3)
	}
	if got, ok := out["skipped_count"].(float64); !ok || got != 1 {
		t.Fatalf(`out["skipped_count"] = %v, want %v`, out["skipped_count"], 1)
	}
	preview, _ := out["preview"].([]any)
	if len(preview) != 3 {
		t.Fatalf("len(preview) = %d, want %d", len(preview), 3)
	}
	first, _ := preview[0].(map[string]any)
	if first["description"] != "Coffee" {
		t.Fatalf(`first["description"] = %v, want %v`, first["description"], "Coffee")
	}
	if got, ok := first["amount_cents"].(float64); !ok || got != 400 {
		t.Fatalf(`first["amount_cents"] = %v, want %v`, first["amount_cents"], 400)
	}
	if first["payer_csv_name"] != "Bob" {
		t.Fatalf(`first["payer_csv_name"] = %v, want %v`, first["payer_csv_name"], "Bob")
	}
	if out["group_id"] != nil {
		t.Fatalf(`dry_run must not create a group: out["group_id"] = %v, want nil`, out["group_id"])
	}

	// --- Commit ---
	body["dry_run"] = false
	resp, out = request(t, "POST", base+"/v1/imports/splitwise", body, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusCreated)
	}
	gid, _ := out["group_id"].(string)
	if gid == "" {
		t.Fatalf("gid is empty, want non-empty")
	}

	// Read back the group; Alice must be a member; expenses must total 3.
	resp, exps := requestList(t, "GET", base+"/v1/groups/"+gid+"/expenses", nil, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	if len(exps) != 3 {
		t.Fatalf("len(exps) = %d, want %d", len(exps), 3)
	}
}

func TestImportSplitwise_ThreeMembers(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL
	_, cookieA := registerUser(t, base, "alice@example.com", "passwordpassword", "Alice")

	// Three rows mirroring the trip-to-tokio test fixture:
	// 1. Single-creditor (Alice paid for everyone): 1 expense.
	// 2. Single-creditor on a different user (Bob paid): 1 expense.
	// 3. Multi-creditor (Bob and Carol both paid): 2 expenses with [k/K] suffix.
	csv := "Date,Description,Category,Cost,Currency,Alice,Bob,Carol\n" +
		"2024-01-01,Brunch,Dining out,90.00,EUR,67.50,-45.00,-22.50\n" + // alice paid 90 (creditor: positive)
		"2024-01-02,Otro,General,3.00,EUR,-3.00,1.50,1.50\n" + // bob+carol paid (multi-creditor)
		"2024-01-03,FinalP,Childcare,90.00,EUR,22.50,45.00,-67.50\n" // alice+bob paid (multi-creditor)

	body := map[string]any{
		"csv":              csv,
		"group_name":       "Trip",
		"default_currency": "EUR",
		"members": []map[string]any{
			{"csv_name": "Alice", "email": "alice@example.com"},
			{"csv_name": "Bob", "email": "bob@example.com"},
			{"csv_name": "Carol", "email": "carol@example.com"},
		},
		"dry_run": true,
	}
	resp, out := request(t, "POST", base+"/v1/imports/splitwise", body, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusOK)
	}
	// Row 1 -> 1 expense; row 2 -> 2 expenses; row 3 -> 2 expenses. Total 5.
	if got, ok := out["expense_count"].(float64); !ok || got != 5 {
		t.Fatalf(`out["expense_count"] = %v, want %v`, out["expense_count"], 5)
	}
	preview, _ := out["preview"].([]any)
	if len(preview) != 5 {
		t.Fatalf("len(preview) = %d, want %d", len(preview), 5)
	}

	// Commit and verify the group has the three members + 5 expenses.
	body["dry_run"] = false
	resp, out = request(t, "POST", base+"/v1/imports/splitwise", body, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusCreated)
	}
	gid, _ := out["group_id"].(string)
	if gid == "" {
		t.Fatalf("gid is empty, want non-empty")
	}

	resp, exps := requestList(t, "GET", base+"/v1/groups/"+gid+"/expenses", nil, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	if len(exps) != 5 {
		t.Fatalf("len(exps) = %d, want %d", len(exps), 5)
	}

	// The group listing reports 3 members and the imported group is reachable.
	resp, all := requestList(t, "GET", base+"/v1/groups", nil, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	var found bool
	for _, g := range all {
		if g["id"] == gid {
			found = true
			members, _ := g["members"].([]any)
			if len(members) != 3 {
				t.Fatalf("len(members) = %d, want %d", len(members), 3)
			}
		}
	}
	if !found {
		t.Fatalf("imported group should appear in /v1/groups: found = false, want true")
	}

	// At least one expense should have the [k/K] suffix from the multi-creditor decomposition.
	var sawSuffix bool
	for _, e := range exps {
		desc, _ := e["description"].(string)
		if strings.Contains(desc, "[1/2]") || strings.Contains(desc, "[2/2]") {
			sawSuffix = true
		}
	}
	if !sawSuffix {
		t.Fatalf("expected a [k/K]-suffixed description from multi-creditor decomposition: sawSuffix = false, want true")
	}
}

func TestImportSplitwise_MixedCurrenciesAreSurfaced(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL
	_, cookieA := registerUser(t, base, "alice@example.com", "passwordpassword", "Alice")

	// Two rows, two different currencies. dothesplit groups are
	// single-currency: the response must list both ISO codes in
	// `csv_currencies` so the UI can warn, and the preview rows must carry
	// the chosen group currency (not the per-row CSV currency) since that
	// is what the committed rows will end up with.
	csv := splitwiseHeader +
		"2024-01-01,Coffee,Dining out,4.00,EUR,-2.00,2.00\n" +
		"2024-01-02,Hotel,Hotel,200.00,USD,100.00,-100.00\n"
	body := map[string]any{
		"csv":              csv,
		"group_name":       "Mixed",
		"default_currency": "EUR",
		"members": []map[string]any{
			{"csv_name": "Alice", "email": "alice@example.com"},
			{"csv_name": "Bob", "email": "bob-stub@example.com"},
		},
		"dry_run": true,
	}
	resp, out := request(t, "POST", base+"/v1/imports/splitwise", body, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusOK)
	}

	csvCurrencies, _ := out["csv_currencies"].([]any)
	if len(csvCurrencies) != 2 {
		t.Fatalf("len(csvCurrencies) = %d, want %d", len(csvCurrencies), 2)
	}
	if csvCurrencies[0] != "EUR" {
		t.Fatalf("csvCurrencies[0] = %v, want %v", csvCurrencies[0], "EUR")
	}
	if csvCurrencies[1] != "USD" {
		t.Fatalf("csvCurrencies[1] = %v, want %v", csvCurrencies[1], "USD")
	}

	// Every preview row reports the chosen group currency.
	preview, _ := out["preview"].([]any)
	if got := len(preview); got < 2 {
		t.Fatalf("len(preview) = %v, want >= %v", got, 2)
	}
	for _, row := range preview {
		m, _ := row.(map[string]any)
		if m["currency"] != "EUR" {
			t.Fatalf(`m["currency"] = %v, want %v`, m["currency"], "EUR")
		}
	}

	// Commit and verify the committed expenses use the group currency too.
	body["dry_run"] = false
	resp, out = request(t, "POST", base+"/v1/imports/splitwise", body, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusCreated)
	}
	gid, _ := out["group_id"].(string)
	resp, exps := requestList(t, "GET", base+"/v1/groups/"+gid+"/expenses", nil, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	if len(exps) != 2 {
		t.Fatalf("len(exps) = %d, want %d", len(exps), 2)
	}
	for _, e := range exps {
		if e["currency"] != "EUR" {
			t.Fatalf(`imported expenses must ride the group currency: e["currency"] = %v, want %v`, e["currency"], "EUR")
		}
	}
}

func TestImportSplitwise_Settlements(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL
	_, cookieA := registerUser(t, base, "alice@example.com", "passwordpassword", "Alice")

	// Mirrors the vacuna-5g shape: one expense plus a Payment row that
	// closes part of the resulting debt. The Payment row must produce a
	// settlement, not an expense.
	csv := splitwiseHeader +
		"2024-01-01,Coffee,Dining out,4.00,EUR,-2.00,2.00\n" + // Bob paid; Alice owes 2
		"2024-01-02,Alice paid Bob,Payment,2.00,EUR,2.00,-2.00\n" // Alice settles 2 with Bob
	body := map[string]any{
		"csv":              csv,
		"group_name":       "Vacuna",
		"default_currency": "EUR",
		"members": []map[string]any{
			{"csv_name": "Alice", "email": "alice@example.com"},
			{"csv_name": "Bob", "email": "bob-stub@example.com"},
		},
		"dry_run": true,
	}

	// Dry run: 1 expense, 1 settlement, 0 skipped, balances both zero.
	resp, out := request(t, "POST", base+"/v1/imports/splitwise", body, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusOK)
	}
	if got, ok := out["expense_count"].(float64); !ok || got != 1 {
		t.Fatalf(`out["expense_count"] = %v, want %v`, out["expense_count"], 1)
	}
	if got, ok := out["settlement_count"].(float64); !ok || got != 1 {
		t.Fatalf(`out["settlement_count"] = %v, want %v`, out["settlement_count"], 1)
	}
	if got, ok := out["skipped_count"].(float64); !ok || got != 0 {
		t.Fatalf(`out["skipped_count"] = %v, want %v`, out["skipped_count"], 0)
	}
	stPrev, _ := out["settlement_preview"].([]any)
	if len(stPrev) != 1 {
		t.Fatalf("len(stPrev) = %d, want %d", len(stPrev), 1)
	}
	first, _ := stPrev[0].(map[string]any)
	if first["from_csv_name"] != "Alice" {
		t.Fatalf(`first["from_csv_name"] = %v, want %v`, first["from_csv_name"], "Alice")
	}
	if first["to_csv_name"] != "Bob" {
		t.Fatalf(`first["to_csv_name"] = %v, want %v`, first["to_csv_name"], "Bob")
	}
	if got, ok := first["amount_cents"].(float64); !ok || got != 200 {
		t.Fatalf(`first["amount_cents"] = %v, want %v`, first["amount_cents"], 200)
	}
	bals, _ := out["balances"].([]any)
	if len(bals) != 2 {
		t.Fatalf("len(bals) = %d, want %d", len(bals), 2)
	}
	for _, b := range bals {
		m, _ := b.(map[string]any)
		if got, ok := m["net_cents"].(float64); !ok || got != 0 {
			t.Fatalf(`balances must net to zero after expense + matching settlement: m["net_cents"] = %v, want %v`, m["net_cents"], 0)
		}
	}

	// Commit: group has 1 expense and 1 settlement; the /balances endpoint
	// agrees with the projection (zero on both sides).
	body["dry_run"] = false
	resp, out = request(t, "POST", base+"/v1/imports/splitwise", body, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusCreated)
	}
	gid, _ := out["group_id"].(string)
	if gid == "" {
		t.Fatalf("gid is empty, want non-empty")
	}

	resp, exps := requestList(t, "GET", base+"/v1/groups/"+gid+"/expenses", nil, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	if len(exps) != 1 {
		t.Fatalf("Payment row must NOT be imported as an expense: len(exps) = %d, want %d", len(exps), 1)
	}

	resp, sts := requestList(t, "GET", base+"/v1/groups/"+gid+"/settlements", nil, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	if len(sts) != 1 {
		t.Fatalf("len(sts) = %d, want %d", len(sts), 1)
	}
	if got, ok := sts[0]["amount_cents"].(float64); !ok || got != 200 {
		t.Fatalf(`sts[0]["amount_cents"] = %v, want %v`, sts[0]["amount_cents"], 200)
	}

	// /balances should report zero for both members (expense + settlement cancel).
	resp, balOut := request(t, "GET", base+"/v1/groups/"+gid+"/balances", nil, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	netList, _ := balOut["net"].([]any)
	if len(netList) != 2 {
		t.Fatalf("len(netList) = %d, want %d", len(netList), 2)
	}
	for _, n := range netList {
		row, _ := n.(map[string]any)
		if got, ok := row["net_cents"].(float64); !ok || got != 0 {
			t.Fatalf(`row["net_cents"] = %v, want %v`, row["net_cents"], 0)
		}
	}
}

func TestImportSplitwise_BadHeader(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL
	_, cookieA := registerUser(t, base, "a@test.dev", "passwordpassword", "Alice")
	body := map[string]any{
		"csv":              "Day,Description,Category,Cost,Currency,Alice,Bob\n",
		"group_name":       "X",
		"default_currency": "EUR",
		"members": []map[string]any{
			{"csv_name": "Alice", "email": "a@test.dev"},
			{"csv_name": "Bob", "email": "b@test.dev"},
		},
		"dry_run": true,
	}
	resp, _ := request(t, "POST", base+"/v1/imports/splitwise", body, cookieA)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusBadRequest)
	}
}

func TestImportSplitwise_Oversized(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL
	_, cookieA := registerUser(t, base, "a@test.dev", "passwordpassword", "Alice")
	csv := splitwiseHeader + strings.Repeat("a", 300*1024)
	body := map[string]any{
		"csv":              csv,
		"group_name":       "X",
		"default_currency": "EUR",
		"members": []map[string]any{
			{"csv_name": "Alice", "email": "a@test.dev"},
			{"csv_name": "Bob", "email": "b@test.dev"},
		},
		"dry_run": true,
	}
	// The OpenAPI maxLength rejects this at JSON decode time only if the
	// generator enforces it. Our handler also enforces it via Parse; we
	// accept either path as long as the response is 4xx.
	resp, _ := request(t, "POST", base+"/v1/imports/splitwise", body, cookieA)
	if resp.StatusCode < 400 {
		t.Fatalf("resp.StatusCode = %v, want >= %v", resp.StatusCode, 400)
	}
	if resp.StatusCode >= 500 {
		t.Fatalf("resp.StatusCode = %v, want < %v", resp.StatusCode, 500)
	}
}

func TestImportSplitwise_StubUserNoEnumeration(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL

	_, cookieA := registerUser(t, base, "alice@example.com", "passwordpassword", "Alice")
	// Pre-register Bob so he's a real user for the second request.
	_, _ = registerUser(t, base, "bob-real@example.com", "passwordpassword", "Bob")

	csv := splitwiseHeader + "2024-01-01,Coffee,Dining out,4.00,EUR,-2.00,2.00\n"

	mk := func(email string) map[string]any {
		return map[string]any{
			"csv":              csv,
			"group_name":       "Prost",
			"default_currency": "EUR",
			"members": []map[string]any{
				{"csv_name": "Alice", "email": "alice@example.com"},
				{"csv_name": "Bob", "email": email},
			},
			"dry_run": true,
		}
	}

	respReal, outReal := request(t, "POST", base+"/v1/imports/splitwise", mk("bob-real@example.com"), cookieA)
	respStub, outStub := request(t, "POST", base+"/v1/imports/splitwise", mk("nobody@example.com"), cookieA)

	if respReal.StatusCode != http.StatusOK {
		t.Fatalf("respReal.StatusCode = %v, want %v", respReal.StatusCode, http.StatusOK)
	}
	if respStub.StatusCode != http.StatusOK {
		t.Fatalf("respStub.StatusCode = %v, want %v", respStub.StatusCode, http.StatusOK)
	}
	// The two responses differ only in the echoed email; everything else
	// (counts, preview content, ordering) must match exactly so the
	// caller can't tell whether the address was already registered.
	if !reflect.DeepEqual(outStub["expense_count"], outReal["expense_count"]) {
		t.Fatalf(`outStub["expense_count"] = %v, want %v`, outStub["expense_count"], outReal["expense_count"])
	}
	if !reflect.DeepEqual(outStub["skipped_count"], outReal["skipped_count"]) {
		t.Fatalf(`outStub["skipped_count"] = %v, want %v`, outStub["skipped_count"], outReal["skipped_count"])
	}
	if !reflect.DeepEqual(outStub["group_name"], outReal["group_name"]) {
		t.Fatalf(`outStub["group_name"] = %v, want %v`, outStub["group_name"], outReal["group_name"])
	}
	if !reflect.DeepEqual(outStub["preview"], outReal["preview"]) {
		t.Fatalf(`outStub["preview"] = %v, want %v`, outStub["preview"], outReal["preview"])
	}
}
