package repo_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/julian-alarcon/dothesplit/server/internal/repo/sqlite"
)

// schemaShape is the engine-neutral view of a migrated schema. Column types
// are deliberately omitted: they differ by design (UUID->TEXT, BYTEA->BLOB...).
type schemaShape struct {
	// columns maps table -> column -> NOT NULL.
	columns map[string]map[string]bool
	// pks maps table -> comma-joined sorted primary key columns.
	pks map[string]string
	// uniques maps table -> sorted list of comma-joined unique constraint columns.
	uniques map[string][]string
	// indexes is the sorted set of explicitly created (CREATE INDEX) index names.
	indexes []string
}

// parityAllowlist holds intentional "table.column" differences (presence or
// nullability), mapped to a one-line reason. Empty: the engines match today.
var parityAllowlist = map[string]string{}

// TestSchemaParity migrates a fresh Postgres and a fresh SQLite to the latest
// version and asserts both expose the same tables, columns, nullability,
// primary keys, unique constraints and explicit index names.
func TestSchemaParity(t *testing.T) {
	if testing.Short() {
		t.Skip("integration: needs Docker/testcontainers")
	}
	ctx := context.Background()

	pool, _ := startPG(ctx, t)
	for _, q := range readMigrationsFiltered(t, ".up.sql", false) {
		_, err := pool.Exec(ctx, q)
		require.NoError(t, err, "applying postgres up migration")
	}
	pg := pgShape(ctx, t, pool)
	lite := sqliteShape(ctx, t)
	// Guard against a vacuous pass (e.g. an introspection query matching nothing).
	require.Greater(t, len(pg.columns), 10, "postgres introspection found too few tables")
	require.NotEmpty(t, pg.indexes, "postgres introspection found no indexes")
	require.NotEmpty(t, pg.uniques, "postgres introspection found no unique constraints")

	t.Run("tables", func(t *testing.T) {
		require.Equal(t, sortedKeys(pg.columns), sortedKeys(lite.columns))
	})

	t.Run("columns", func(t *testing.T) {
		for _, tbl := range sortedKeys(pg.columns) {
			pgCols, liteCols := pg.columns[tbl], lite.columns[tbl]
			if liteCols == nil {
				continue // reported by the tables subtest
			}
			for _, col := range unionKeys(pgCols, liteCols) {
				key := tbl + "." + col
				if _, ok := parityAllowlist[key]; ok {
					continue
				}
				pn, inPG := pgCols[col]
				ln, inLite := liteCols[col]
				if !inPG || !inLite {
					t.Errorf("%s: present on postgres=%v sqlite=%v", key, inPG, inLite)
					continue
				}
				if pn != ln {
					t.Errorf("%s: NOT NULL postgres=%v sqlite=%v", key, pn, ln)
				}
			}
		}
	})

	t.Run("primary_keys", func(t *testing.T) {
		require.Equal(t, pg.pks, lite.pks)
	})

	t.Run("unique_constraints", func(t *testing.T) {
		require.Equal(t, pg.uniques, lite.uniques)
	})

	t.Run("index_names", func(t *testing.T) {
		require.Equal(t, pg.indexes, lite.indexes)
	})
}

func pgShape(ctx context.Context, t *testing.T, pool *pgxpool.Pool) schemaShape {
	t.Helper()
	s := schemaShape{columns: map[string]map[string]bool{}, pks: map[string]string{}, uniques: map[string][]string{}}

	rows, err := pool.Query(ctx, `
		SELECT c.table_name, c.column_name, c.is_nullable = 'NO'
		FROM information_schema.columns c
		JOIN information_schema.tables t
		  ON t.table_schema = c.table_schema AND t.table_name = c.table_name
		WHERE c.table_schema = 'public' AND t.table_type = 'BASE TABLE'
		  AND c.table_name <> 'schema_migrations'`)
	require.NoError(t, err)
	for rows.Next() {
		var tbl, col string
		var notNull bool
		require.NoError(t, rows.Scan(&tbl, &col, &notNull))
		addCol(s.columns, tbl, col, notNull)
	}
	require.NoError(t, rows.Err())

	// Primary key and unique constraints, columns sorted per constraint.
	rows, err = pool.Query(ctx, `
		SELECT rel.relname, con.contype::text,
		       string_agg(att.attname, ',' ORDER BY att.attname)
		FROM pg_constraint con
		JOIN pg_class rel ON rel.oid = con.conrelid
		JOIN pg_namespace ns ON ns.oid = rel.relnamespace
		JOIN pg_attribute att ON att.attrelid = rel.oid AND att.attnum = ANY (con.conkey)
		WHERE ns.nspname = 'public' AND con.contype IN ('p', 'u')
		  AND rel.relname <> 'schema_migrations'
		GROUP BY rel.relname, con.conname, con.contype`)
	require.NoError(t, err)
	for rows.Next() {
		var tbl, typ, cols string
		require.NoError(t, rows.Scan(&tbl, &typ, &cols))
		if typ == "p" {
			s.pks[tbl] = cols
		} else {
			s.uniques[tbl] = append(s.uniques[tbl], cols)
		}
	}
	require.NoError(t, rows.Err())
	sortUniques(s.uniques)

	// Explicit indexes: exclude those backing PK/UNIQUE constraints.
	rows, err = pool.Query(ctx, `
		SELECT i.indexname FROM pg_indexes i
		WHERE i.schemaname = 'public' AND i.tablename <> 'schema_migrations'
		  AND NOT EXISTS (
		    SELECT 1 FROM pg_constraint con
		    JOIN pg_class ic ON ic.oid = con.conindid
		    WHERE ic.relname = i.indexname AND con.contype IN ('p', 'u'))
		ORDER BY 1`)
	require.NoError(t, err)
	for rows.Next() {
		var name string
		require.NoError(t, rows.Scan(&name))
		s.indexes = append(s.indexes, name)
	}
	require.NoError(t, rows.Err())
	return s
}

func sqliteShape(ctx context.Context, t *testing.T) schemaShape {
	t.Helper()
	// sqlite.Open applies the embedded migrations; a second handle reads the
	// same file through the driver it registers.
	dsn := "file:" + filepath.Join(t.TempDir(), "parity.db")
	store, err := sqlite.Open(ctx, dsn, nil)
	require.NoError(t, err)
	t.Cleanup(store.Close)
	db, err := sql.Open("sqlite", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	s := schemaShape{columns: map[string]map[string]bool{}, pks: map[string]string{}, uniques: map[string][]string{}}
	pkCols := map[string][]string{}

	// The sqlite migrator keeps no bookkeeping table; skip internal sqlite_* tables.
	rows, err := db.QueryContext(ctx, `
		SELECT m.name, p.name, p."notnull", p.pk
		FROM sqlite_master m, pragma_table_info(m.name) p
		WHERE m.type = 'table' AND m.name NOT LIKE 'sqlite_%'`)
	require.NoError(t, err)
	for rows.Next() {
		var tbl, col string
		var notNull, pk int
		require.NoError(t, rows.Scan(&tbl, &col, &notNull, &pk))
		// PK columns count as NOT NULL (implicit on Postgres). Note: SQLite still
		// accepts NULL in a TEXT PK not declared NOT NULL (legacy quirk).
		addCol(s.columns, tbl, col, notNull == 1 || pk > 0)
		if pk > 0 {
			pkCols[tbl] = append(pkCols[tbl], col)
		}
	}
	require.NoError(t, rows.Err())
	for tbl, cols := range pkCols {
		sort.Strings(cols)
		s.pks[tbl] = strings.Join(cols, ",")
	}

	// UNIQUE constraints declared in CREATE TABLE (origin 'u').
	rows, err = db.QueryContext(ctx, `
		SELECT m.name, group_concat(ii.name, ',')
		FROM sqlite_master m,
		     pragma_index_list(m.name) il,
		     pragma_index_info(il.name) ii
		WHERE m.type = 'table' AND m.name NOT LIKE 'sqlite_%' AND il.origin = 'u'
		GROUP BY m.name, il.name`)
	require.NoError(t, err)
	for rows.Next() {
		var tbl, cols string
		require.NoError(t, rows.Scan(&tbl, &cols))
		parts := strings.Split(cols, ",")
		sort.Strings(parts)
		s.uniques[tbl] = append(s.uniques[tbl], strings.Join(parts, ","))
	}
	require.NoError(t, rows.Err())
	sortUniques(s.uniques)

	// Explicit indexes have SQL; autoindexes (PK/UNIQUE) have NULL sql.
	rows, err = db.QueryContext(ctx, `
		SELECT name FROM sqlite_master
		WHERE type = 'index' AND sql IS NOT NULL ORDER BY 1`)
	require.NoError(t, err)
	for rows.Next() {
		var name string
		require.NoError(t, rows.Scan(&name))
		s.indexes = append(s.indexes, name)
	}
	require.NoError(t, rows.Err())
	return s
}

func addCol(m map[string]map[string]bool, tbl, col string, notNull bool) {
	if m[tbl] == nil {
		m[tbl] = map[string]bool{}
	}
	m[tbl][col] = notNull
}

func sortUniques(m map[string][]string) {
	for _, v := range m {
		sort.Strings(v)
	}
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func unionKeys(a, b map[string]bool) []string {
	set := map[string]bool{}
	for k := range a {
		set[k] = true
	}
	for k := range b {
		set[k] = true
	}
	return sortedKeys(set)
}
