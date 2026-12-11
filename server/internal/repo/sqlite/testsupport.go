package sqlite

import (
	"context"
	"time"

	"github.com/julian-alarcon/dothesplit/server/internal/repo"
)

// Engine-correct counterparts to the postgres package's test-support methods,
// so one integration test can run against either engine. See the postgres
// package doc comments for intent.

func (s *Store) SeedSMTPConfig(ctx context.Context) error {
	return s.SeedSMTPConfigAt(ctx, "localhost", 2525)
}

func (s *Store) SeedSMTPConfigAt(ctx context.Context, host string, port int) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO smtp_config (id, host, port, from_address, tls_mode, updated_at)
		VALUES (1, ?, ?, 'noreply@example.test', 'none', ?)
		ON CONFLICT (id) DO UPDATE SET
			host = excluded.host, port = excluded.port,
			from_address = excluded.from_address, tls_mode = excluded.tls_mode
	`, host, port, tsVal(time.Now().UTC()))
	return err
}

func (s *Store) PinLatestCodeHash(ctx context.Context, purpose string, codeHash []byte) (int64, error) {
	res, err := s.db.ExecContext(ctx, `
		UPDATE email_verification_tokens
		SET code_hash = ?, attempts = 0
		WHERE id = (
			SELECT id FROM email_verification_tokens
			WHERE consumed_at IS NULL AND purpose = ?
			ORDER BY created_at DESC LIMIT 1
		)
	`, codeHash, purpose)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (s *Store) ExpireActiveTokens(ctx context.Context, purpose string) error {
	past := tsVal(time.Now().UTC().Add(-time.Minute))
	_, err := s.db.ExecContext(ctx,
		`UPDATE email_verification_tokens SET expires_at = ? WHERE consumed_at IS NULL AND purpose = ?`, past, purpose)
	return err
}

func (s *Store) CountVerificationTokens(ctx context.Context, purpose, userID string, activeOnly bool) (int, error) {
	q := `SELECT count(*) FROM email_verification_tokens WHERE purpose = ?`
	args := []any{purpose}
	if userID != "" {
		args = append(args, userID)
		q += ` AND user_id = ?`
	}
	if activeOnly {
		q += ` AND consumed_at IS NULL`
	}
	var n int
	err := s.db.QueryRowContext(ctx, q, args...).Scan(&n)
	return n, err
}

func (s *Store) CountActiveUsers(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM users WHERE deleted_at IS NULL`).Scan(&n)
	return n, err
}

func (s *Store) UserDisplayName(ctx context.Context, userID string) (string, error) {
	var name string
	err := s.db.QueryRowContext(ctx, `SELECT display_name FROM users WHERE id = ?`, userID).Scan(&name)
	return name, err
}

func (s *Store) RecurringNextRun(ctx context.Context, id string) (time.Time, error) {
	var raw string
	if err := s.db.QueryRowContext(ctx, `SELECT next_run_at FROM recurring_expenses WHERE id = ?`, id).Scan(&raw); err != nil {
		return time.Time{}, err
	}
	return scanTS(raw), nil
}

// BreakRecurringTemplate points a template's split at a non-existent user so
// materializing it fails on the splits FK (mid-write, after the expense insert).
func (s *Store) BreakRecurringTemplate(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE recurring_expenses SET split_template = ? WHERE id = ?`,
		`[{"user_id":"00000000-0000-0000-0000-00000000dead"}]`, id)
	return err
}

// DeadLetterOutbox marks every unsent outbox row as having exhausted its
// delivery attempts, as a long SMTP outage would.
func (s *Store) DeadLetterOutbox(ctx context.Context, lastErr string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE email_outbox SET attempts = 5, last_error = ? WHERE sent_at IS NULL`, lastErr)
	return err
}

// OutboxBodies returns the body of every outbox row for template, oldest first.
func (s *Store) OutboxBodies(ctx context.Context, template string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT body FROM email_outbox WHERE template = ? ORDER BY created_at, id`, template)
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

func (s *Store) OutboxRows(ctx context.Context, template string) ([]repo.OutboxRow, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, template, attempts, last_error, sent_at, next_attempt_at, created_at
		FROM email_outbox WHERE template = ? ORDER BY created_at, id`, template)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repo.OutboxRow
	for rows.Next() {
		var o repo.OutboxRow
		var next, created string
		var sent *string
		if err := rows.Scan(&o.ID, &o.Template, &o.Attempts, &o.LastError, &sent, &next, &created); err != nil {
			return nil, err
		}
		o.SentAt = scanTSPtr(sent)
		o.NextAttemptAt = scanTS(next)
		o.CreatedAt = scanTS(created)
		out = append(out, o)
	}
	return out, rows.Err()
}

func (s *Store) MakeOutboxDue(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE email_outbox SET next_attempt_at = ? WHERE sent_at IS NULL`,
		tsVal(time.Now().UTC().Add(-time.Second)))
	return err
}

// SetExpenseDescription writes a description verbatim, bypassing the API, so
// tests can plant legacy bytes (e.g. invalid UTF-8 from an old CSV import).
func (s *Store) SetExpenseDescription(ctx context.Context, id, desc string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE expenses SET description = ? WHERE id = ?`, desc, id)
	return err
}
