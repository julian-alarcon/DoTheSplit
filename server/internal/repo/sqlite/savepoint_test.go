package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"sync"
	"testing"
	"uuid"

	"github.com/julian-alarcon/dothesplit/server/internal/repo"
)

// recordingPublisher captures every signal the store publishes.
type recordingPublisher struct {
	mu  sync.Mutex
	got []string
}

func (p *recordingPublisher) PublishCommitted(ev repo.ActivityEventSignal) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.got = append(p.got, ev.Action)
}

func (p *recordingPublisher) actions() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.got...)
}

func signal(action string) repo.ActivityEventSignal {
	return repo.ActivityEventSignal{ID: uuid.New(), GroupID: uuid.New(), Action: action}
}

func newSavepointStore(t *testing.T) (*Store, *recordingPublisher) {
	t.Helper()
	pub := &recordingPublisher{}
	return NewStore(openTestDB(t), pub), pub
}

// TestSavepointSignalsPublishedOnlyAfterOuterCommit: signals from a released
// savepoint join the parent and reach the publisher only on the outer commit;
// a rolled-back savepoint's signals never do.
func TestSavepointSignalsPublishedOnlyAfterOuterCommit(t *testing.T) {
	ctx := context.Background()
	store, pub := newSavepointStore(t)

	tx, err := store.Begin(ctx)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	recordSignal(tx, signal("outer"))

	kept, err := tx.Savepoint(ctx)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	recordSignal(kept, signal("kept"))
	if err := kept.Commit(ctx); err != nil {
		t.Fatalf("kept.Commit(ctx): %v", err)
	}
	if err := kept.Rollback(ctx); err != nil {
		t.Fatalf("deferred rollback after release is a no-op: kept.Rollback(ctx): %v", err)
	}
	if got := pub.actions(); len(got) != 0 {
		t.Fatalf("released savepoint must not publish before the outer commit: pub.actions() = %v, want empty", got)
	}

	dropped, err := tx.Savepoint(ctx)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	recordSignal(dropped, signal("dropped"))
	if err := dropped.Rollback(ctx); err != nil {
		t.Fatalf("dropped.Rollback(ctx): %v", err)
	}
	if err := dropped.Commit(ctx); !errors.Is(err, sql.ErrTxDone) {
		t.Fatalf("error = %v, want %v", err, sql.ErrTxDone)
	}

	// Nested: inner released into a middle savepoint that is then rolled back.
	middle, err := tx.Savepoint(ctx)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	inner, err := middle.Savepoint(ctx)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	recordSignal(inner, signal("nested-dropped"))
	if err := inner.Commit(ctx); err != nil {
		t.Fatalf("inner.Commit(ctx): %v", err)
	}
	if err := middle.Rollback(ctx); err != nil {
		t.Fatalf("middle.Rollback(ctx): %v", err)
	}

	if got := pub.actions(); len(got) != 0 {
		t.Fatalf("pub.actions() = %v, want empty", got)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("tx.Commit(ctx): %v", err)
	}
	if got, want := pub.actions(), []string{"outer", "kept"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("pub.actions() = %v, want %v", got, want)
	}
}

// TestSavepointSignalsDroppedOnOuterRollback: a released savepoint's signals
// are still discarded when the outer transaction rolls back.
func TestSavepointSignalsDroppedOnOuterRollback(t *testing.T) {
	ctx := context.Background()
	store, pub := newSavepointStore(t)

	tx, err := store.Begin(ctx)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	sp, err := tx.Savepoint(ctx)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	recordSignal(sp, signal("released"))
	if err := sp.Commit(ctx); err != nil {
		t.Fatalf("sp.Commit(ctx): %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("tx.Rollback(ctx): %v", err)
	}
	if got := pub.actions(); len(got) != 0 {
		t.Fatalf("pub.actions() = %v, want empty", got)
	}
}
