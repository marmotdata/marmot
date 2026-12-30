package postgres_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// Saving an asset once read each row of a table on a connection that had saved some while the tables were small, as it kept the plans it made then. So what Postgres reads for one asset may not grow with how many there are.
func TestSavingManyAssetsReadsNoMoreForEach(t *testing.T) {
	const few, many = 200, 1600
	steps := []struct{ name, sql string }{
		{"insert", `INSERT INTO assets (id, name, mrn, type, providers, tags, created_by) SELECT 'a' || g, 'asset ' || g, 'mrn://asset/table/x/' || g, 'Table', '{X}', '{one,two}', 'test' FROM generate_series($1::int, $2::int) g`},
		{"document", `INSERT INTO documentation (mrn, content, source) SELECT 'mrn://asset/table/x/' || g, 'words of ' || g, 'test' FROM generate_series($1::int, $2::int) g`},
		{"confirm the document", `UPDATE documentation SET open_as_of = updated_at WHERE mrn IN (SELECT 'mrn://asset/table/x/' || g FROM generate_series($1::int, $2::int) g)`},
		{"change the tags", `UPDATE assets SET tags = '{three}' WHERE id IN (SELECT 'a' || g FROM generate_series($1::int, $2::int) g)`},
		{"change the columns", `UPDATE assets SET schema = '{"columns": "[{\"name\": \"nr\"}]"}' WHERE id IN (SELECT 'a' || g FROM generate_series($1::int, $2::int) g)`},
		{"rename", `UPDATE assets SET name = name || ' again', description = 'new' WHERE id IN (SELECT 'a' || g FROM generate_series($1::int, $2::int) g)`},
		{"resolve the MRN", `SELECT marmot_resolve_asset_mrn('mrn://asset/table/x/' || g) FROM generate_series($1::int, $2::int) g`},
		{"make a stub", `UPDATE assets SET is_stub = true WHERE id IN (SELECT 'a' || g FROM generate_series($1::int, $2::int) g)`},
	}
	for name, before := range map[string]int{"looked at while empty": 0, "looked at with one asset": 1, "looked at with sixty": 60} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			pool := pgtest.TempDB(t)
			conn, err := pool.Acquire(ctx)
			require.NoError(t, err)
			defer conn.Release()
			run := func(sql string, args ...any) {
				t.Helper()
				_, err := conn.Exec(ctx, sql, args...)
				require.NoError(t, err)
			}
			// No autovacuum may come between and make the plans good
			for _, table := range []string{"assets", "search_index", "search_words", "search_name_words", "document_words", "documentation", "asset_tags"} {
				run(`ALTER TABLE ` + table + ` SET (autovacuum_enabled = off)`)
			}
			if before > 0 {
				run(steps[0].sql, 1, before)
				run(steps[1].sql, 1, before)
			}
			run(`VACUUM ANALYZE`)
			// The connection has saved single ones by now, more than the five after which it keeps a plan
			for n := range 8 {
				for _, step := range steps[:len(steps)-1] {
					run(step.sql, 1001+n, 1001+n)
				}
			}
			run(`BEGIN`)
			read := func() (rows int64) {
				t.Helper()
				// Of a table what was read of it whole and of an index its entries, in this transaction
				require.NoError(t, conn.QueryRow(ctx, `SELECT sum(pg_stat_get_xact_tuples_returned(oid))::bigint FROM pg_class WHERE relnamespace = 'public'::regnamespace AND relkind IN ('r', 'i')`).Scan(&rows))
				return rows
			}
			save := func(from, count int) (each []float64) {
				t.Helper()
				for _, step := range steps {
					start := read()
					run(step.sql, from, from+count-1)
					each = append(each, float64(read()-start)/float64(count))
				}
				return each
			}
			first, then := save(10001, few), save(20001, many)
			for i, step := range steps {
				t.Logf("%s: %.1f rows read for each of %d, %.1f for each of %d more", step.name, first[i], few, then[i], many)
				assert.Less(t, then[i], 1.5*first[i]+10, step.name)
			}
			var left int
			require.NoError(t, conn.QueryRow(ctx, `SELECT count(*) FROM (SELECT of_type, of_id FROM search_words UNION ALL SELECT of_type, of_id FROM document_words UNION ALL SELECT of_type, of_id FROM search_name_words) w
				WHERE NOT EXISTS (SELECT 1 FROM search_index WHERE type = of_type AND entity_id = of_id)`).Scan(&left))
			assert.Zero(t, left, "the words of what is no longer in the search index go with it")
			run(`ROLLBACK`)
		})
	}
}
