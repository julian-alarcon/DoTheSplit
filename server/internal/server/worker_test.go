package server_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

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
	require.Equal(t, http.StatusCreated, resp.StatusCode, group)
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
	require.Equal(t, http.StatusCreated, resp.StatusCode, tmpl)
	templateID := tmpl["id"].(string)
	require.NoError(t, ts.raw().BreakRecurringTemplate(ctx, templateID))

	smtpSrv := startFakeSMTP(t)
	configureFakeSMTP(t, ts, smtpSrv)
	require.NoError(t, ts.mailerSvc.Enqueue(ctx, nil, "dest@test.dev", "smtp_test",
		service.TemplateVars{DisplayName: "Dest"}))

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	err := worker.RunOnce(ctx, ts.recurringSvc, ts.mailerSvc, logger)
	require.True(t, errors.Is(err, service.ErrRecurringSkipped), "recurring failure must be returned: %v", err)
	require.ErrorContains(t, err, templateID)

	msgs := smtpSrv.messages()
	require.Len(t, msgs, 1, "outbox must still drain when the recurring tick fails")
	require.Equal(t, []string{"dest@test.dev"}, msgs[0].To)
	rows, err := ts.raw().OutboxRows(ctx, "smtp_test")
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.NotNil(t, rows[0].SentAt)
}
