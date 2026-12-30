package postgres_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// Deleting many assets in one statement once compared each of them with each row of search_index, and each word of their names with each word there is.
func TestDeletingManyAssetsAtOnce(t *testing.T) {
	const many = 20000
	for name, small := range map[string]bool{"tables nobody analysed": false, "a connection that deleted single ones from small tables": true} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			pool := pgtest.TempDB(t)
			fill, err := pool.Acquire(ctx)
			require.NoError(t, err)
			defer fill.Release()
			conn, err := pool.Acquire(ctx)
			require.NoError(t, err)
			defer conn.Release()
			run := func(on *pgxpool.Conn, sql string, args ...any) {
				t.Helper()
				_, err := on.Exec(ctx, sql, args...)
				require.NoError(t, err)
			}
			add := func(from, to int) {
				t.Helper()
				run(fill, `INSERT INTO assets (id, name, mrn, type, providers, tags, created_by) SELECT 'a' || g, 'asset ' || g, 'mrn://asset/table/x/' || g, 'Table', '{X}', '{one,two}', 'test' FROM generate_series($1::int, $2::int) g`, from, to)
			}
			run(fill, `SET enable_seqscan = off`)
			run(conn, `SET statement_timeout = '20s'`)
			if small {
				// Emptied, the tables are small and their indexes are not, which makes reading a whole one look cheap
				add(1, many)
				run(fill, `SET session_replication_role = replica`)
				run(fill, `DELETE FROM assets`)
				run(fill, `DELETE FROM search_index`)
				run(fill, `DELETE FROM asset_tags`)
				run(fill, `DELETE FROM search_name_words`)
				run(fill, `DELETE FROM search_words`)
				run(fill, `DELETE FROM summary_counts`)
				run(fill, `SET session_replication_role = origin`)
				run(fill, `VACUUM ANALYZE assets, search_index, asset_tags, search_name_words, search_words, summary_counts`)
				add(1, 8)
				for n := range 8 {
					run(conn, `DELETE FROM assets WHERE id = 'a' || $1::int`, n+1)
				}
			}
			add(1, many+3)
			run(fill, `INSERT INTO search_index (type, entity_id, name, search_text, url_path, updated_at) VALUES ('glossary', 'a1', 'asset 1', '', '/glossary/a1', now())`)

			// The rows of other tables that go with each asset take their time too, which grows with the number of assets
			run(fill, `ALTER TABLE assets DISABLE TRIGGER ALL`)
			run(fill, `ALTER TABLE assets ENABLE TRIGGER search_index_asset_sync_delete`)
			start := time.Now()
			run(conn, `DELETE FROM assets WHERE id <> ALL ('{a7,a8,a9}')`)
			t.Logf("deleting %d assets took %s", many, time.Since(start))

			var left []string
			for _, sql := range []string{
				`SELECT coalesce(array_agg(type || ' ' || entity_id ORDER BY type, entity_id), '{}') FROM search_index`,
				`SELECT coalesce(array_agg(asset_id || ' ' || tag ORDER BY asset_id, tag), '{}') FROM asset_tags`,
				`SELECT coalesce(array_agg(of_type || ' ' || of_id || ' ' || word ORDER BY of_type, of_id, word), '{}') FROM search_name_words`,
				`SELECT coalesce(array_agg(dimension || ' ' || key || ' ' || count ORDER BY dimension, key), '{}') FROM summary_counts WHERE count <> 0 AND key <> 'glossary'`,
			} {
				var rows []string
				require.NoError(t, conn.QueryRow(ctx, sql).Scan(&rows))
				left = append(left, rows...)
			}
			assert.Equal(t, []string{
				"asset a7", "asset a8", "asset a9", "glossary a1",
				"a7 one", "a7 two", "a8 one", "a8 two", "a9 one", "a9 two",
				"asset a7 7", "asset a7 asset", "asset a8 8", "asset a8 asset", "asset a9 9", "asset a9 asset", "glossary a1 1", "glossary a1 asset",
				"entity_type asset 3", "provider X 3", "tag one 3", "tag two 3", "type Table 3",
			}, left)
		})
	}
}
