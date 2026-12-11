package sqlite

import (
	"context"
	"database/sql"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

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
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	recordSignal(tx, signal("outer"))

	kept, err := tx.Savepoint(ctx)
	require.NoError(t, err)
	recordSignal(kept, signal("kept"))
	require.NoError(t, kept.Commit(ctx))
	require.NoError(t, kept.Rollback(ctx), "deferred rollback after release is a no-op")
	require.Empty(t, pub.actions(), "released savepoint must not publish before the outer commit")

	dropped, err := tx.Savepoint(ctx)
	require.NoError(t, err)
	recordSignal(dropped, signal("dropped"))
	require.NoError(t, dropped.Rollback(ctx))
	require.ErrorIs(t, dropped.Commit(ctx), sql.ErrTxDone)

	// Nested: inner released into a middle savepoint that is then rolled back.
	middle, err := tx.Savepoint(ctx)
	require.NoError(t, err)
	inner, err := middle.Savepoint(ctx)
	require.NoError(t, err)
	recordSignal(inner, signal("nested-dropped"))
	require.NoError(t, inner.Commit(ctx))
	require.NoError(t, middle.Rollback(ctx))

	require.Empty(t, pub.actions())
	require.NoError(t, tx.Commit(ctx))
	require.Equal(t, []string{"outer", "kept"}, pub.actions())
}

// TestSavepointSignalsDroppedOnOuterRollback: a released savepoint's signals
// are still discarded when the outer transaction rolls back.
func TestSavepointSignalsDroppedOnOuterRollback(t *testing.T) {
	ctx := context.Background()
	store, pub := newSavepointStore(t)

	tx, err := store.Begin(ctx)
	require.NoError(t, err)
	sp, err := tx.Savepoint(ctx)
	require.NoError(t, err)
	recordSignal(sp, signal("released"))
	require.NoError(t, sp.Commit(ctx))
	require.NoError(t, tx.Rollback(ctx))
	require.Empty(t, pub.actions())
}
