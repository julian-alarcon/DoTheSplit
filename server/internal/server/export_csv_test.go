package server_test

import (
	"bytes"
	"encoding/csv"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

// downloadCSV issues an authenticated GET to the export endpoint and
// returns the parsed CSV. Helper because the endpoint streams text/csv
// rather than JSON, so the standard request() helper does not fit.
func downloadCSV(t *testing.T, base, groupID string, cred *http.Cookie) (*http.Response, [][]string, []byte) {
	t.Helper()
	req, err := http.NewRequest("GET", base+"/v1/groups/"+groupID+"/export.csv", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	applyAuth(req, cred)
	resp, err := testHTTPClient.Do(req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return resp, nil, body
	}
	r := csv.NewReader(bytes.NewReader(body))
	r.FieldsPerRecord = -1
	rows, err := r.ReadAll()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	return resp, rows, body
}

func TestExportGroupCSV_GoldenPath(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL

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

	// Two expenses, each split equally, plus a partial settlement.
	resp, _ = request(t, "POST", base+"/v1/groups/"+gid+"/expenses", map[string]any{
		"description":  "Hotel",
		"amount_cents": 20000,
		"payer_id":     userA["id"],
		"mode":         "equal",
		"notes":        "good view",
		"splits": []map[string]any{
			{"user_id": userA["id"]}, {"user_id": userB["id"]},
		},
	}, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
	}

	resp, _ = request(t, "POST", base+"/v1/groups/"+gid+"/expenses", map[string]any{
		"description":  "Coffee",
		"amount_cents": 600,
		"payer_id":     userB["id"],
		"mode":         "equal",
		"splits": []map[string]any{
			{"user_id": userA["id"]}, {"user_id": userB["id"]},
		},
	}, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
	}

	resp, _ = request(t, "POST", base+"/v1/groups/"+gid+"/settlements", map[string]any{
		"from_user_id": userB["id"],
		"to_user_id":   userA["id"],
		"amount_cents": 5000,
		"note":         "partial",
	}, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
	}

	resp, rows, _ := downloadCSV(t, base, gid, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	if got := resp.Header.Get("Content-Type"); got != "text/csv; charset=utf-8" {
		t.Fatalf(`resp.Header.Get("Content-Type") = %q, want %q`, got, "text/csv; charset=utf-8")
	}
	cd := resp.Header.Get("Content-Disposition")
	if !strings.Contains(cd, "attachment") {
		t.Fatalf("cd = %q, want it to contain %v", cd, "attachment")
	}
	if !strings.Contains(cd, "trip_") {
		t.Fatalf("cd = %q, want it to contain %v", cd, "trip_")
	}
	if !strings.Contains(cd, "_export.csv") {
		t.Fatalf("cd = %q, want it to contain %v", cd, "_export.csv")
	}

	if got := len(rows); got < 4 {
		t.Fatalf("len(rows) = %v, want >= %v", got, 4)
	} // header + 2 expenses + 1 settlement + footer
	if want := []string{"Date", "Description", "Category", "Cost", "Currency", "Time", "Payer", "Notes", "Created", "CreatedBy", "Alice", "Bob"}; !reflect.DeepEqual(rows[0], want) {
		t.Fatalf("rows[0] = %v, want %v", rows[0], want)
	}

	body := rows[1 : len(rows)-1]
	if len(body) != 3 {
		t.Fatalf("len(body) = %d, want %d", len(body), 3)
	}

	hotel := body[0]
	if hotel[1] != "Hotel" {
		t.Fatalf("hotel[1] = %q, want %q", hotel[1], "Hotel")
	}
	if hotel[3] != "200.00" {
		t.Fatalf("hotel[3] = %q, want %q", hotel[3], "200.00")
	}
	if hotel[4] != "EUR" {
		t.Fatalf("hotel[4] = %q, want %q", hotel[4], "EUR")
	}
	if hotel[6] != "Alice" {
		t.Fatalf("hotel[6] = %q, want %q", hotel[6], "Alice")
	}
	if hotel[7] != "good view" {
		t.Fatalf("hotel[7] = %q, want %q", hotel[7], "good view")
	}
	if hotel[10] != "100.00" {
		t.Fatalf("hotel[10] = %q, want %q", hotel[10], "100.00")
	}
	if hotel[11] != "-100.00" {
		t.Fatalf("hotel[11] = %q, want %q", hotel[11], "-100.00")
	}

	coffee := body[1]
	if coffee[1] != "Coffee" {
		t.Fatalf("coffee[1] = %q, want %q", coffee[1], "Coffee")
	}
	if coffee[3] != "6.00" {
		t.Fatalf("coffee[3] = %q, want %q", coffee[3], "6.00")
	}
	if coffee[6] != "Bob" {
		t.Fatalf("coffee[6] = %q, want %q", coffee[6], "Bob")
	}
	if coffee[10] != "-3.00" {
		t.Fatalf("coffee[10] = %q, want %q", coffee[10], "-3.00")
	}
	if coffee[11] != "3.00" {
		t.Fatalf("coffee[11] = %q, want %q", coffee[11], "3.00")
	}

	settle := body[2]
	if settle[1] != "partial" {
		t.Fatalf("settle[1] = %q, want %q", settle[1], "partial")
	}
	if settle[2] != "Payment" {
		t.Fatalf("settle[2] = %q, want %q", settle[2], "Payment")
	}
	if settle[3] != "50.00" {
		t.Fatalf("settle[3] = %q, want %q", settle[3], "50.00")
	}
	if settle[6] != "Bob" {
		t.Fatalf("settle[6] = %q, want %q", settle[6], "Bob")
	}
	// from-user (Bob) gains the amount; to-user (Alice) loses it.
	if settle[10] != "-50.00" {
		t.Fatalf("settle[10] = %q, want %q", settle[10], "-50.00")
	}
	if settle[11] != "50.00" {
		t.Fatalf("settle[11] = %q, want %q", settle[11], "50.00")
	}

	footer := rows[len(rows)-1]
	if footer[1] != "Total balance" {
		t.Fatalf("footer[1] = %q, want %q", footer[1], "Total balance")
	}
	// Alice net = +100 - 3 - 50 = +47. Bob = mirror.
	if footer[10] != "47.00" {
		t.Fatalf("footer[10] = %q, want %q", footer[10], "47.00")
	}
	if footer[11] != "-47.00" {
		t.Fatalf("footer[11] = %q, want %q", footer[11], "-47.00")
	}
}

func TestExportGroupCSV_NotMemberForbidden(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL

	_, cookieA := registerUser(t, base, "alice@example.com", "passwordpassword", "Alice")
	_, cookieC := registerUser(t, base, "carol@example.com", "passwordpassword", "Carol")
	_, _ = registerUser(t, base, "bob@example.com", "passwordpassword", "Bob")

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

	resp, _, _ = downloadCSV(t, base, gid, cookieC)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusForbidden)
	}
}

func TestExportGroupCSV_HeaderShape(t *testing.T) {
	// The export must keep the strict 5-column Splitwise prefix, then
	// the optional named band, then the per-member columns. This locks
	// the contract that the legacy Splitwise importer relies on (it
	// skips the optional middle band and treats only the trailing
	// columns as users).
	ts := setup(t)
	base := ts.srv.URL
	_, cookieA := registerUser(t, base, "alice@example.com", "passwordpassword", "Alice")
	_, _ = registerUser(t, base, "bob@example.com", "passwordpassword", "Bob")
	resp, group := request(t, "POST", base+"/v1/groups",
		map[string]any{"name": "Trip"}, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
	}
	gid := group["id"].(string)
	resp, _ = request(t, "POST", base+"/v1/groups/"+gid+"/members",
		map[string]any{"email": "bob@example.com"}, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
	}

	resp, rows, raw := downloadCSV(t, base, gid, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	for i, want := range []string{"Date", "Description", "Category", "Cost", "Currency"} {
		if rows[0][i] != want {
			t.Fatalf("rows[0][i] = %q, want %q", rows[0][i], want)
		}
	}
	for _, name := range []string{"Time", "Payer", "Notes", "Created", "CreatedBy"} {
		if got := strings.Join(rows[0], ","); !strings.Contains(got, name) {
			t.Fatalf(`%s: strings.Join(rows[0], ",") = %q, want it to contain %v`, name, got, name)
		}
	}
	// The body always ends with a Total balance footer regardless of
	// whether there is any expense data.
	if !strings.Contains(string(raw), "Total balance") {
		t.Fatalf("string(raw) = %q, want it to contain %v", string(raw), "Total balance")
	}
}
