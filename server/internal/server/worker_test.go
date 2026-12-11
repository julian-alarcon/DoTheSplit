package server_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/julian-alarcon/dothesplit/server/internal/service"
	"github.com/julian-alarcon/dothesplit/server/internal/worker"
)

// TestWorkerRunOnceDrainsOutboxDespiteRecurringError pins that a failing
// recurring tick (broken template) is returned by RunOnce but never skips the
// outbox drain: the queued email is still delivered in the same tick.
func TestWorkerRunOnceDrainsOutboxDespiteRecurringError(t *testing.T) {
	if testing.Short() {
		t.Skip("integration: needs Docker/testcontainers")
	}
	ts := setup(t)
	base := ts.srv.URL
	ctx := context.Background()

	alice, aCookie := registerUser(t, base, "alice@test.dev", "passwordpassword", "Alice")
	resp, group := request(t, "POST", base+"/v1/groups", map[string]any{
		"name": "Solo", "default_currency": "EUR",
	}, aCookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", group, resp.StatusCode, http.StatusCreated)
	}
	groupID := group["id"].(string)

	resp, tmpl := request(t, "POST", base+"/v1/groups/"+groupID+"/recurring-expenses", map[string]any{
		"payer_id":     alice["id"].(string),
		"amount_cents": 500,
		"description":  "Broken",
		"mode":         "equal",
		"splits":       []map[string]any{{"user_id": alice["id"].(string)}},
		"cadence":      "daily",
		"next_run_at":  time.Now().Add(-time.Minute).UTC().Format(time.RFC3339),
	}, aCookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", tmpl, resp.StatusCode, http.StatusCreated)
	}
	templateID := tmpl["id"].(string)
	if err := ts.raw().BreakRecurringTemplate(ctx, templateID); err != nil {
		t.Fatalf("ts.raw().BreakRecurringTemplate(ctx, templateID): %v", err)
	}

	smtpSrv := startFakeSMTP(t)
	configureFakeSMTP(t, ts, smtpSrv)
	if err := ts.mailerSvc.Enqueue(ctx, nil, "dest@test.dev", "smtp_test",
		service.TemplateVars{DisplayName: "Dest"}); err != nil {
		t.Fatalf("ts.mailerSvc.Enqueue: %v", err)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	err := worker.RunOnce(ctx, ts.recurringSvc, ts.mailerSvc, logger)
	if !errors.Is(err, service.ErrRecurringSkipped) {
		t.Fatalf("recurring failure must be returned: %v: errors.Is(err, service.ErrRecurringSkipped) = false, want true", err)
	}
	if err == nil || !strings.Contains(err.Error(), templateID) {
		t.Fatalf("error = %v, want it to contain %q", err, templateID)
	}

	msgs := smtpSrv.messages()
	if len(msgs) != 1 {
		t.Fatalf("outbox must still drain when the recurring tick fails: len(msgs) = %d, want %d", len(msgs), 1)
	}
	if want := []string{"dest@test.dev"}; !reflect.DeepEqual(msgs[0].To, want) {
		t.Fatalf("msgs[0].To = %v, want %v", msgs[0].To, want)
	}
	rows, err := ts.raw().OutboxRows(ctx, "smtp_test")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("len(rows) = %d, want %d", len(rows), 1)
	}
	if rows[0].SentAt == nil {
		t.Fatalf("rows[0].SentAt = nil, want non-nil")
	}
}
