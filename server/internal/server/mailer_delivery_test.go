package server_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/julian-alarcon/dothesplit/server/internal/service"
)

// TestOutboxDeliversAndMarksSent drives DispatchOutbox against a real (fake)
// SMTP listener: a queued email is delivered once, marked sent, and never
// claimed again.
func TestOutboxDeliversAndMarksSent(t *testing.T) {
	ts := setup(t)
	ctx := context.Background()
	smtpSrv := startFakeSMTP(t)
	configureFakeSMTP(t, ts, smtpSrv)

	require.NoError(t, ts.mailerSvc.Enqueue(ctx, nil, "dest@test.dev", "smtp_test",
		service.TemplateVars{DisplayName: "Dest"}))

	sent, err := ts.mailerSvc.DispatchOutbox(ctx, 50)
	require.NoError(t, err)
	require.Equal(t, 1, sent)

	msgs := smtpSrv.messages()
	require.Len(t, msgs, 1)
	require.Equal(t, "noreply@example.test", msgs[0].From)
	require.Equal(t, []string{"dest@test.dev"}, msgs[0].To)
	require.Contains(t, msgs[0].Data, "To: dest@test.dev")
	require.Contains(t, msgs[0].Data, "Subject:")

	rows, err := ts.raw().OutboxRows(ctx, "smtp_test")
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.NotNil(t, rows[0].SentAt, "delivered row must be marked sent")
	require.EqualValues(t, 0, rows[0].Attempts)

	// A sent row is never claimed again, even when "due".
	require.NoError(t, ts.raw().MakeOutboxDue(ctx))
	sent, err = ts.mailerSvc.DispatchOutbox(ctx, 50)
	require.NoError(t, err)
	require.Equal(t, 0, sent)
	require.Len(t, smtpSrv.messages(), 1)
}

// TestOutboxRetryBackoffAndDeadLetter pins the failure path: each rejected
// attempt bumps attempts and schedules next_attempt_at per backoff() (1m, 5m,
// 15m, 1h, 6h); after 5 failures the row is dead-lettered and never claimed
// again, even once the SMTP server recovers.
func TestOutboxRetryBackoffAndDeadLetter(t *testing.T) {
	ts := setup(t)
	ctx := context.Background()
	smtpSrv := startFakeSMTP(t)
	smtpSrv.setReject(true)
	configureFakeSMTP(t, ts, smtpSrv)

	require.NoError(t, ts.mailerSvc.Enqueue(ctx, nil, "dest@test.dev", "smtp_test",
		service.TemplateVars{DisplayName: "Dest"}))

	wantDelay := []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour, 6 * time.Hour}
	for i, delay := range wantDelay {
		require.NoError(t, ts.raw().MakeOutboxDue(ctx))
		before := time.Now().UTC()
		sent, err := ts.mailerSvc.DispatchOutbox(ctx, 50)
		after := time.Now().UTC()
		require.NoError(t, err)
		require.Equal(t, 0, sent)

		rows, err := ts.raw().OutboxRows(ctx, "smtp_test")
		require.NoError(t, err)
		require.Len(t, rows, 1)
		row := rows[0]
		require.EqualValues(t, i+1, row.Attempts, "attempt %d", i+1)
		require.Nil(t, row.SentAt)
		require.NotNil(t, row.LastError)
		require.Contains(t, *row.LastError, "550")
		// Allow a little clock slack between the test host and the DB.
		require.WithinRange(t, row.NextAttemptAt,
			before.Add(delay).Add(-2*time.Second), after.Add(delay).Add(2*time.Second),
			"attempt %d must back off by %s", i+1, delay)
	}

	// Dead-lettered: even due and with SMTP healthy again, it is not claimed.
	smtpSrv.setReject(false)
	require.NoError(t, ts.raw().MakeOutboxDue(ctx))
	sent, err := ts.mailerSvc.DispatchOutbox(ctx, 50)
	require.NoError(t, err)
	require.Equal(t, 0, sent)
	require.Empty(t, smtpSrv.messages())

	rows, err := ts.raw().OutboxRows(ctx, "smtp_test")
	require.NoError(t, err)
	require.EqualValues(t, 5, rows[0].Attempts)
	require.Nil(t, rows[0].SentAt)
}

// TestOutboxWaitsWhileSMTPUnconfigured: without an smtp_config row nothing is
// claimed, so the row keeps its attempts for when the admin fixes the config.
func TestOutboxWaitsWhileSMTPUnconfigured(t *testing.T) {
	ts := setup(t)
	ctx := context.Background()

	require.NoError(t, ts.mailerSvc.Enqueue(ctx, nil, "dest@test.dev", "smtp_test",
		service.TemplateVars{DisplayName: "Dest"}))
	sent, err := ts.mailerSvc.DispatchOutbox(ctx, 50)
	require.NoError(t, err)
	require.Equal(t, 0, sent)

	rows, err := ts.raw().OutboxRows(ctx, "smtp_test")
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.EqualValues(t, 0, rows[0].Attempts)
	require.Nil(t, rows[0].SentAt)

	// Once configured, the waiting row goes out.
	smtpSrv := startFakeSMTP(t)
	configureFakeSMTP(t, ts, smtpSrv)
	sent, err = ts.mailerSvc.DispatchOutbox(ctx, 50)
	require.NoError(t, err)
	require.Equal(t, 1, sent)
	require.Len(t, smtpSrv.messages(), 1)
}
