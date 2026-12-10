package server_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/julian-alarcon/dothesplit/server/internal/service"
)

// TestRecurringTickMaterializesAndAdvances drives the worker's main loop:
// create a recurring template due in the past via the public API, run
// RecurringService.Tick() the way the in-process worker does, and assert
// (a) exactly one expense row appears, (b) next_run_at advances by one
// cadence step, (c) Tick() is idempotent in the same window.
func TestRecurringTickMaterializesAndAdvances(t *testing.T) {
	if testing.Short() {
		t.Skip("integration: needs Docker/testcontainers")
	}
	ts := setup(t)
	base := ts.srv.URL

	// Two members so an "equal" split has something to divide.
	alice, aCookie := registerUser(t, base, "alice@test.dev", "passwordpassword", "Alice")
	bob, _ := registerUser(t, base, "bob@test.dev", "passwordpassword", "Bob")

	resp, group := request(t, "POST", base+"/v1/groups", map[string]any{
		"name":             "House",
		"default_currency": "EUR",
	}, aCookie)
	require.Equal(t, http.StatusCreated, resp.StatusCode, group)
	groupID := group["id"].(string)

	resp, _ = request(t, "POST", base+"/v1/groups/"+groupID+"/members", map[string]any{
		"email": "bob@test.dev",
	}, aCookie)
	require.Equal(t, http.StatusCreated, resp.StatusCode)
	_ = bob

	// Pick any seeded category.
	resp, cats := requestList(t, "GET", base+"/v1/categories", nil, aCookie)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.NotEmpty(t, cats)
	categoryID := cats[0]["id"].(string)

	// Schedule a daily template due 30 seconds ago. Tick() filters on
	// next_run_at <= now() so anything in the past qualifies.
	dueAt := time.Now().Add(-30 * time.Second).UTC()
	resp, body := request(t, "POST", base+"/v1/groups/"+groupID+"/recurring-expenses", map[string]any{
		"payer_id":     alice["id"].(string),
		"category_id":  categoryID,
		"amount_cents": 1000,
		"currency":     "EUR",
		"description":  "Rent",
		"mode":         "equal",
		"splits": []map[string]any{
			{"user_id": alice["id"].(string)},
			{"user_id": bob["id"].(string)},
		},
		"cadence":     "daily",
		"next_run_at": dueAt.Format(time.RFC3339),
	}, aCookie)
	require.Equal(t, http.StatusCreated, resp.StatusCode, body)
	templateID := body["id"].(string)

	// Run the worker's tick path directly. The in-process worker calls exactly
	// this method on each tick.
	created, err := ts.recurringSvc.Tick(context.Background())
	require.NoError(t, err)
	require.Equal(t, 1, created, "tick must materialize the one due template")

	// Exactly one expense exists for the group.
	resp, items := requestList(t, "GET", base+"/v1/groups/"+groupID+"/expenses", nil, aCookie)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Len(t, items, 1, "tick materialized expense should be visible via /expenses")
	require.EqualValues(t, 1000, items[0]["amount_cents"])
	require.Equal(t, "Rent", items[0]["description"])

	// next_run_at must have advanced by exactly one cadence step (24h).
	nextRun, err := ts.raw().RecurringNextRun(context.Background(), templateID)
	require.NoError(t, err)
	advance := nextRun.Sub(dueAt)
	require.InDelta(t, 24*time.Hour, advance, float64(time.Second), "daily cadence must advance by 24h")

	// Idempotency: ticking again immediately materializes nothing because
	// next_run_at is now in the future.
	created, err = ts.recurringSvc.Tick(context.Background())
	require.NoError(t, err)
	require.Equal(t, 0, created, "second tick in the same window must be a no-op")
}

// TestRecurringTickCadenceVariants asserts that each supported cadence
// advances next_run_at by the expected calendar offset. Daily/weekly/biweekly
// are exact-day arithmetic; monthly/yearly use AddDate's calendar semantics.
func TestRecurringTickCadenceVariants(t *testing.T) {
	if testing.Short() {
		t.Skip("integration: needs Docker/testcontainers")
	}
	ts := setup(t)
	base := ts.srv.URL

	alice, aCookie := registerUser(t, base, "alice@test.dev", "passwordpassword", "Alice")

	resp, group := request(t, "POST", base+"/v1/groups", map[string]any{
		"name":             "Solo",
		"default_currency": "EUR",
	}, aCookie)
	require.Equal(t, http.StatusCreated, resp.StatusCode, group)
	groupID := group["id"].(string)

	resp, cats := requestList(t, "GET", base+"/v1/categories", nil, aCookie)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	categoryID := cats[0]["id"].(string)

	// Use a fixed past date that does not span a DST transition in any
	// likely host timezone (CET/CEST shifts at end of March and end of
	// October). January→January is safely DST-stable in both hemispheres.
	due := time.Date(2024, 1, 15, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		cadence string
		delta   func(time.Time) time.Time
	}{
		{"daily", func(t time.Time) time.Time { return t.AddDate(0, 0, 1) }},
		{"weekly", func(t time.Time) time.Time { return t.AddDate(0, 0, 7) }},
		{"biweekly", func(t time.Time) time.Time { return t.AddDate(0, 0, 14) }},
		{"monthly", func(t time.Time) time.Time { return t.AddDate(0, 1, 0) }},
		{"yearly", func(t time.Time) time.Time { return t.AddDate(1, 0, 0) }},
	}

	for _, tc := range cases {
		t.Run(tc.cadence, func(t *testing.T) {
			resp, body := request(t, "POST", base+"/v1/groups/"+groupID+"/recurring-expenses", map[string]any{
				"payer_id":     alice["id"].(string),
				"category_id":  categoryID,
				"amount_cents": 100,
				"currency":     "EUR",
				"description":  "T-" + tc.cadence,
				"mode":         "equal",
				"splits":       []map[string]any{{"user_id": alice["id"].(string)}},
				"cadence":      tc.cadence,
				"next_run_at":  due.Format(time.RFC3339),
			}, aCookie)
			require.Equal(t, http.StatusCreated, resp.StatusCode, body)
			templateID := body["id"].(string)

			created, err := ts.recurringSvc.Tick(context.Background())
			require.NoError(t, err)
			require.GreaterOrEqual(t, created, 1)

			nextRun, err := ts.raw().RecurringNextRun(context.Background(), templateID)
			require.NoError(t, err)
			require.True(t, nextRun.UTC().Equal(tc.delta(due)),
				"%s: expected %s, got %s", tc.cadence, tc.delta(due), nextRun.UTC())
		})
	}
}

// TestRecurringTickIsolatesFailingTemplate pins that one template failing
// mid-write (splits FK violation after the expense insert) is rolled back on its
// own savepoint and reported, while the other due template in the same batch
// still materializes. Before this, one bad row aborted the whole tick forever.
func TestRecurringTickIsolatesFailingTemplate(t *testing.T) {
	if testing.Short() {
		t.Skip("integration: needs Docker/testcontainers")
	}
	ts := setup(t)
	base := ts.srv.URL
	ctx := context.Background()

	alice, aCookie := registerUser(t, base, "alice@test.dev", "passwordpassword", "Alice")
	resp, group := request(t, "POST", base+"/v1/groups", map[string]any{
		"name":             "Solo",
		"default_currency": "EUR",
	}, aCookie)
	require.Equal(t, http.StatusCreated, resp.StatusCode, group)
	groupID := group["id"].(string)

	resp, cats := requestList(t, "GET", base+"/v1/categories", nil, aCookie)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	categoryID := cats[0]["id"].(string)

	// The broken template is due first so it is processed before the good one.
	create := func(desc string, due time.Time) string {
		resp, body := request(t, "POST", base+"/v1/groups/"+groupID+"/recurring-expenses", map[string]any{
			"payer_id":     alice["id"].(string),
			"category_id":  categoryID,
			"amount_cents": 500,
			"currency":     "EUR",
			"description":  desc,
			"mode":         "equal",
			"splits":       []map[string]any{{"user_id": alice["id"].(string)}},
			"cadence":      "daily",
			"next_run_at":  due.Format(time.RFC3339),
		}, aCookie)
		require.Equal(t, http.StatusCreated, resp.StatusCode, body)
		return body["id"].(string)
	}
	brokenDue := time.Now().Add(-2 * time.Minute).UTC().Truncate(time.Second)
	brokenID := create("Broken", brokenDue)
	goodID := create("Good", time.Now().Add(-1*time.Minute).UTC())
	require.NoError(t, ts.raw().BreakRecurringTemplate(ctx, brokenID))

	created, err := ts.recurringSvc.Tick(ctx)
	require.Equal(t, 1, created, "the healthy template must still materialize")
	require.True(t, errors.Is(err, service.ErrRecurringSkipped), "skipped template must be reported: %v", err)
	require.ErrorContains(t, err, brokenID)

	// Only the good expense exists: the broken one's expense insert was undone.
	resp, items := requestList(t, "GET", base+"/v1/groups/"+groupID+"/expenses", nil, aCookie)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Len(t, items, 1)
	require.Equal(t, "Good", items[0]["description"])

	// The broken template did not advance, so it is retried next tick.
	nextRun, err := ts.raw().RecurringNextRun(ctx, brokenID)
	require.NoError(t, err)
	require.True(t, nextRun.Equal(brokenDue), "broken template must stay due, got %s", nextRun)
	nextRun, err = ts.raw().RecurringNextRun(ctx, goodID)
	require.NoError(t, err)
	require.True(t, nextRun.After(time.Now()), "good template must advance")

	// Next tick: the broken one fails again, nothing is double-materialized.
	created, err = ts.recurringSvc.Tick(ctx)
	require.Equal(t, 0, created)
	require.True(t, errors.Is(err, service.ErrRecurringSkipped))
}

// recurringNotifyFixture registers Alice (payer, in the split, opted in), Bob
// (in the group, not in the split, opted in) and Carol (in the split, opted
// out), in one EUR group. Users register before SMTP is configured so they
// auto-verify. Returns the group id and a helper that creates a daily 10.00 EUR
// template split equally between Alice and Carol, due at the given time.
func recurringNotifyFixture(t *testing.T, ts *testStack) (string, func(due time.Time) string) {
	t.Helper()
	base := ts.srv.URL
	alice, aCookie := registerUser(t, base, "alice@test.dev", "passwordpassword", "Alice")
	_, bCookie := registerUser(t, base, "bob@test.dev", "passwordpassword", "Bob")
	carol, _ := registerUser(t, base, "carol@test.dev", "passwordpassword", "Carol")

	resp, group := request(t, "POST", base+"/v1/groups", map[string]any{
		"name":             "House",
		"default_currency": "EUR",
	}, aCookie)
	require.Equal(t, http.StatusCreated, resp.StatusCode, group)
	groupID := group["id"].(string)
	for _, email := range []string{"bob@test.dev", "carol@test.dev"} {
		resp, _ = request(t, "POST", base+"/v1/groups/"+groupID+"/members", map[string]any{"email": email}, aCookie)
		require.Equal(t, http.StatusCreated, resp.StatusCode)
	}
	for _, c := range []*http.Cookie{aCookie, bCookie} {
		resp, _ = request(t, "PATCH", base+"/v1/me/notifications", map[string]any{"notify_recurring_run": true}, c)
		require.Equal(t, http.StatusOK, resp.StatusCode)
	}

	resp, cats := requestList(t, "GET", base+"/v1/categories", nil, aCookie)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	categoryID := cats[0]["id"].(string)

	create := func(due time.Time) string {
		resp, body := request(t, "POST", base+"/v1/groups/"+groupID+"/recurring-expenses", map[string]any{
			"payer_id":     alice["id"].(string),
			"category_id":  categoryID,
			"amount_cents": 1000,
			"currency":     "EUR",
			"description":  "Internet",
			"mode":         "equal",
			"splits": []map[string]any{
				{"user_id": alice["id"].(string)},
				{"user_id": carol["id"].(string)},
			},
			"cadence":     "daily",
			"next_run_at": due.Format(time.RFC3339),
		}, aCookie)
		require.Equal(t, http.StatusCreated, resp.StatusCode, body)
		return body["id"].(string)
	}
	return groupID, create
}

// bodyFor returns the single outbox body greeting name, failing otherwise.
func bodyFor(t *testing.T, bodies []string, name string) string {
	t.Helper()
	var found []string
	for _, b := range bodies {
		if strings.Contains(b, "Hi "+name+",") {
			found = append(found, b)
		}
	}
	require.Len(t, found, 1, "expected exactly one email for %s in %v", name, bodies)
	return found[0]
}

// TestRecurringRunEmailsOptedInMembers pins the recurring_run notification:
// only opted-in members get it, and it carries total, payer, date and the
// recipient's own share (or that they're not in the split).
func TestRecurringRunEmailsOptedInMembers(t *testing.T) {
	if testing.Short() {
		t.Skip("integration: needs Docker/testcontainers")
	}
	ts := setup(t)
	ctx := context.Background()
	_, create := recurringNotifyFixture(t, ts)
	configureSMTP(t, ts)

	due := time.Now().Add(-1 * time.Minute).UTC()
	create(due)
	created, err := ts.recurringSvc.Tick(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, created)

	bodies, err := ts.raw().OutboxBodies(ctx, "recurring_run")
	require.NoError(t, err)
	require.Len(t, bodies, 2, "Alice and Bob opted in; Carol did not")
	for _, b := range bodies {
		require.NotContains(t, b, "Hi Carol,")
	}

	alice := bodyFor(t, bodies, "Alice")
	require.Contains(t, alice, "Internet")
	require.Contains(t, alice, "Total: 10.00 EUR")
	require.Contains(t, alice, "Paid by: Alice")
	require.Contains(t, alice, "Date: "+due.Format("2006-01-02"))
	require.Contains(t, alice, "Your share: 5.00 EUR")
	// The group link needs WEB_ORIGIN, which the harness leaves unset; it is
	// covered by TestRenderRecurringRun.

	bob := bodyFor(t, bodies, "Bob")
	require.Contains(t, bob, "You are not part of this split.")
	require.NotContains(t, bob, "Your share:")
}

// TestRecurringCatchUpRunsSendOneEmail pins that after downtime only a
// template's latest due run is emailed: earlier catch-up runs are still
// materialized but stay silent.
func TestRecurringCatchUpRunsSendOneEmail(t *testing.T) {
	if testing.Short() {
		t.Skip("integration: needs Docker/testcontainers")
	}
	ts := setup(t)
	ctx := context.Background()
	_, create := recurringNotifyFixture(t, ts)
	configureSMTP(t, ts)

	// Due 2.5 days ago: runs at -2.5d and -1.5d are catch-ups, -0.5d is latest.
	create(time.Now().Add(-60 * time.Hour).UTC())
	total := 0
	for i := 0; i < 4; i++ {
		n, err := ts.recurringSvc.Tick(ctx)
		require.NoError(t, err)
		total += n
	}
	require.Equal(t, 3, total, "every missed run is still materialized")

	bodies, err := ts.raw().OutboxBodies(ctx, "recurring_run")
	require.NoError(t, err)
	require.Len(t, bodies, 2, "one email per opted-in member, for the latest run only")
}

// TestRecurringRunNoEmailWithoutSMTP pins that notifications aren't queued
// while SMTP is unconfigured, so no stale backlog is sent once it is.
func TestRecurringRunNoEmailWithoutSMTP(t *testing.T) {
	if testing.Short() {
		t.Skip("integration: needs Docker/testcontainers")
	}
	ts := setup(t)
	ctx := context.Background()
	_, create := recurringNotifyFixture(t, ts)

	create(time.Now().Add(-1 * time.Minute).UTC())
	created, err := ts.recurringSvc.Tick(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, created)

	bodies, err := ts.raw().OutboxBodies(ctx, "recurring_run")
	require.NoError(t, err)
	require.Empty(t, bodies)
}
