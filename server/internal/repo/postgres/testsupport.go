package postgres

import (
	"context"
	"time"

	"github.com/julian-alarcon/dothesplit/server/internal/repo"
)

// The methods below exist solely for the integration test harness, which needs
// to seed/inspect rows with engine-specific SQL that has no place in the
// production repo interface. They are engine-correct counterparts to the sqlite
// package's equivalents so a single test can run against either engine.

// SeedSMTPConfig writes the single smtp_config row so the API treats the
// instance as SMTP-configured.
func (s *Store) SeedSMTPConfig(ctx context.Context) error {
	return s.SeedSMTPConfigAt(ctx, "localhost", 2525)
}

// SeedSMTPConfigAt is SeedSMTPConfig pointed at a chosen host/port (e.g. an
// in-process fake SMTP server), tls_mode none and no credentials.
func (s *Store) SeedSMTPConfigAt(ctx context.Context, host string, port int) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO smtp_config (id, host, port, from_address, tls_mode)
		VALUES (true, $1, $2, 'noreply@example.test', 'none')
		ON CONFLICT (id) DO UPDATE SET
			host = EXCLUDED.host, port = EXCLUDED.port,
			from_address = EXCLUDED.from_address, tls_mode = EXCLUDED.tls_mode
	`, host, port)
	return err
}

// PinLatestCodeHash overwrites the newest unconsumed token of the given purpose
// with codeHash (attempts reset to 0). Returns the number of rows affected.
func (s *Store) PinLatestCodeHash(ctx context.Context, purpose string, codeHash []byte) (int64, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE email_verification_tokens
		SET code_hash = $1, attempts = 0
		WHERE id = (
			SELECT id FROM email_verification_tokens
			WHERE consumed_at IS NULL AND purpose = $2
			ORDER BY created_at DESC LIMIT 1
		)
	`, codeHash, purpose)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// ExpireActiveTokens force-expires every unconsumed token of the given purpose.
func (s *Store) ExpireActiveTokens(ctx context.Context, purpose string) error {
	_, err := s.pool.Exec(ctx,
		`UPDATE email_verification_tokens SET expires_at = now() - interval '1 minute' WHERE consumed_at IS NULL AND purpose = $1`, purpose)
	return err
}

// CountVerificationTokens counts tokens of a purpose, optionally scoped to a
// user (empty userID = all users) and only unconsumed rows when activeOnly.
func (s *Store) CountVerificationTokens(ctx context.Context, purpose, userID string, activeOnly bool) (int, error) {
	q := `SELECT count(*) FROM email_verification_tokens WHERE purpose = $1`
	args := []any{purpose}
	if userID != "" {
		args = append(args, userID)
		q += ` AND user_id = $2`
	}
	if activeOnly {
		q += ` AND consumed_at IS NULL`
	}
	var n int
	err := s.pool.QueryRow(ctx, q, args...).Scan(&n)
	return n, err
}

// CountActiveUsers counts non-deleted users.
func (s *Store) CountActiveUsers(ctx context.Context) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM users WHERE deleted_at IS NULL`).Scan(&n)
	return n, err
}

// UserDisplayName returns the display_name for a user id (any delete state).
func (s *Store) UserDisplayName(ctx context.Context, userID string) (string, error) {
	var name string
	err := s.pool.QueryRow(ctx, `SELECT display_name FROM users WHERE id = $1`, userID).Scan(&name)
	return name, err
}

// RecurringNextRun returns the next_run_at of a recurring template.
func (s *Store) RecurringNextRun(ctx context.Context, id string) (time.Time, error) {
	var t time.Time
	err := s.pool.QueryRow(ctx, `SELECT next_run_at FROM recurring_expenses WHERE id = $1`, id).Scan(&t)
	return t.UTC(), err
}

// BreakRecurringTemplate points a template's split at a non-existent user so
// materializing it fails on the splits FK (mid-write, after the expense insert).
func (s *Store) BreakRecurringTemplate(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx,
		`UPDATE recurring_expenses SET split_template = $2::jsonb WHERE id = $1`,
		id, `[{"user_id":"00000000-0000-0000-0000-00000000dead"}]`)
	return err
}

// DeadLetterOutbox marks every unsent outbox row as having exhausted its
// delivery attempts, as a long SMTP outage would.
func (s *Store) DeadLetterOutbox(ctx context.Context, lastErr string) error {
	_, err := s.pool.Exec(ctx,
		`UPDATE email_outbox SET attempts = 5, last_error = $1 WHERE sent_at IS NULL`, lastErr)
	return err
}

// OutboxBodies returns the body of every outbox row for template, oldest first.
func (s *Store) OutboxBodies(ctx context.Context, template string) ([]string, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT body FROM email_outbox WHERE template = $1 ORDER BY created_at, id`, template)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var b string
		if err := rows.Scan(&b); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// OutboxRows returns the delivery state (attempts, last_error, sent_at,
// next_attempt_at) of every outbox row for template, oldest first.
func (s *Store) OutboxRows(ctx context.Context, template string) ([]repo.OutboxRow, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, template, attempts, last_error, sent_at, next_attempt_at, created_at
		FROM email_outbox WHERE template = $1 ORDER BY created_at, id`, template)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repo.OutboxRow
	for rows.Next() {
		var o repo.OutboxRow
		if err := rows.Scan(&o.ID, &o.Template, &o.Attempts, &o.LastError, &o.SentAt, &o.NextAttemptAt, &o.CreatedAt); err != nil {
			return nil, err
		}
		o.NextAttemptAt = o.NextAttemptAt.UTC()
		out = append(out, o)
	}
	return out, rows.Err()
}

// MakeOutboxDue pulls every unsent row's next_attempt_at into the past so the
// next dispatch claims it without waiting out the backoff.
func (s *Store) MakeOutboxDue(ctx context.Context) error {
	_, err := s.pool.Exec(ctx,
		`UPDATE email_outbox SET next_attempt_at = now() - interval '1 second' WHERE sent_at IS NULL`)
	return err
}

// SetExpenseDescription writes a description verbatim, bypassing the API.
// Postgres rejects invalid UTF-8 in TEXT, so legacy bad bytes can't exist here.
func (s *Store) SetExpenseDescription(ctx context.Context, id, desc string) error {
	_, err := s.pool.Exec(ctx, `UPDATE expenses SET description = $1 WHERE id = $2`, desc, id)
	return err
}
