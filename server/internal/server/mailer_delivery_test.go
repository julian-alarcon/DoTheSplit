package server_test

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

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

	if err := ts.mailerSvc.Enqueue(ctx, nil, "dest@test.dev", "smtp_test",
		service.TemplateVars{DisplayName: "Dest"}); err != nil {
		t.Fatalf("ts.mailerSvc.Enqueue: %v", err)
	}

	sent, err := ts.mailerSvc.DispatchOutbox(ctx, 50)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if sent != 1 {
		t.Fatalf("sent = %v, want %v", sent, 1)
	}

	msgs := smtpSrv.messages()
	if len(msgs) != 1 {
		t.Fatalf("len(msgs) = %d, want %d", len(msgs), 1)
	}
	if msgs[0].From != "noreply@example.test" {
		t.Fatalf("msgs[0].From = %q, want %q", msgs[0].From, "noreply@example.test")
	}
	if want := []string{"dest@test.dev"}; !reflect.DeepEqual(msgs[0].To, want) {
		t.Fatalf("msgs[0].To = %v, want %v", msgs[0].To, want)
	}
	if !strings.Contains(msgs[0].Data, "To: dest@test.dev") {
		t.Fatalf("msgs[0].Data = %q, want it to contain %v", msgs[0].Data, "To: dest@test.dev")
	}
	if !strings.Contains(msgs[0].Data, "Subject:") {
		t.Fatalf("msgs[0].Data = %q, want it to contain %v", msgs[0].Data, "Subject:")
	}

	rows, err := ts.raw().OutboxRows(ctx, "smtp_test")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("len(rows) = %d, want %d", len(rows), 1)
	}
	if rows[0].SentAt == nil {
		t.Fatalf("delivered row must be marked sent: rows[0].SentAt = nil, want non-nil")
	}
	if rows[0].Attempts != 0 {
		t.Fatalf("rows[0].Attempts = %v, want %v", rows[0].Attempts, 0)
	}

	// A sent row is never claimed again, even when "due".
	if err := ts.raw().MakeOutboxDue(ctx); err != nil {
		t.Fatalf("ts.raw().MakeOutboxDue(ctx): %v", err)
	}
	sent, err = ts.mailerSvc.DispatchOutbox(ctx, 50)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if sent != 0 {
		t.Fatalf("sent = %v, want %v", sent, 0)
	}
	if got := smtpSrv.messages(); len(got) != 1 {
		t.Fatalf("len(smtpSrv.messages()) = %d, want %d", len(got), 1)
	}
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

	if err := ts.mailerSvc.Enqueue(ctx, nil, "dest@test.dev", "smtp_test",
		service.TemplateVars{DisplayName: "Dest"}); err != nil {
		t.Fatalf("ts.mailerSvc.Enqueue: %v", err)
	}

	wantDelay := []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour, 6 * time.Hour}
	for i, delay := range wantDelay {
		if err := ts.raw().MakeOutboxDue(ctx); err != nil {
			t.Fatalf("ts.raw().MakeOutboxDue(ctx): %v", err)
		}
		before := time.Now().UTC()
		sent, err := ts.mailerSvc.DispatchOutbox(ctx, 50)
		after := time.Now().UTC()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if sent != 0 {
			t.Fatalf("sent = %v, want %v", sent, 0)
		}

		rows, err := ts.raw().OutboxRows(ctx, "smtp_test")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(rows) != 1 {
			t.Fatalf("len(rows) = %d, want %d", len(rows), 1)
		}
		row := rows[0]
		if row.Attempts != int16(i+1) {
			t.Fatalf("attempt %d: row.Attempts = %v, want %v", i+1, row.Attempts, int16(i+1))
		}
		if row.SentAt != nil {
			t.Fatalf("row.SentAt = %v, want nil", row.SentAt)
		}
		if row.LastError == nil {
			t.Fatalf("row.LastError = nil, want non-nil")
		}
		if !strings.Contains(*row.LastError, "550") {
			t.Fatalf("*row.LastError = %q, want it to contain %v", *row.LastError, "550")
		}
		// Allow a little clock slack between the test host and the DB.
		if row.NextAttemptAt.Before(before.Add(delay).Add(-2*time.Second)) || row.NextAttemptAt.After(after.Add(delay).Add(2*time.Second)) {
			t.Fatalf("attempt %d must back off by %s: row.NextAttemptAt = %v, want within [%v, %v]", i+1, delay, row.NextAttemptAt, before.Add(delay).Add(-2*time.Second), after.Add(delay).Add(2*time.Second))
		}
	}

	// Dead-lettered: even due and with SMTP healthy again, it is not claimed.
	smtpSrv.setReject(false)
	if err := ts.raw().MakeOutboxDue(ctx); err != nil {
		t.Fatalf("ts.raw().MakeOutboxDue(ctx): %v", err)
	}
	sent, err := ts.mailerSvc.DispatchOutbox(ctx, 50)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if sent != 0 {
		t.Fatalf("sent = %v, want %v", sent, 0)
	}
	if got := smtpSrv.messages(); len(got) != 0 {
		t.Fatalf("smtpSrv.messages() = %v, want empty", got)
	}

	rows, err := ts.raw().OutboxRows(ctx, "smtp_test")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rows[0].Attempts != 5 {
		t.Fatalf("rows[0].Attempts = %v, want %v", rows[0].Attempts, 5)
	}
	if rows[0].SentAt != nil {
		t.Fatalf("rows[0].SentAt = %v, want nil", rows[0].SentAt)
	}
}

// TestOutboxWaitsWhileSMTPUnconfigured: without an smtp_config row nothing is
// claimed, so the row keeps its attempts for when the admin fixes the config.
func TestOutboxWaitsWhileSMTPUnconfigured(t *testing.T) {
	ts := setup(t)
	ctx := context.Background()

	if err := ts.mailerSvc.Enqueue(ctx, nil, "dest@test.dev", "smtp_test",
		service.TemplateVars{DisplayName: "Dest"}); err != nil {
		t.Fatalf("ts.mailerSvc.Enqueue: %v", err)
	}
	sent, err := ts.mailerSvc.DispatchOutbox(ctx, 50)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if sent != 0 {
		t.Fatalf("sent = %v, want %v", sent, 0)
	}

	rows, err := ts.raw().OutboxRows(ctx, "smtp_test")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("len(rows) = %d, want %d", len(rows), 1)
	}
	if rows[0].Attempts != 0 {
		t.Fatalf("rows[0].Attempts = %v, want %v", rows[0].Attempts, 0)
	}
	if rows[0].SentAt != nil {
		t.Fatalf("rows[0].SentAt = %v, want nil", rows[0].SentAt)
	}

	// Once configured, the waiting row goes out.
	smtpSrv := startFakeSMTP(t)
	configureFakeSMTP(t, ts, smtpSrv)
	sent, err = ts.mailerSvc.DispatchOutbox(ctx, 50)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if sent != 1 {
		t.Fatalf("sent = %v, want %v", sent, 1)
	}
	if got := smtpSrv.messages(); len(got) != 1 {
		t.Fatalf("len(smtpSrv.messages()) = %d, want %d", len(got), 1)
	}
}
