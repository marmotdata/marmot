package postgres_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestCommentsStoredBeforeAreFound(t *testing.T) {
	pool := pgtest.TempDB(t)
	for _, m := range migrateTo(t, pool, 0) {
		if strings.HasSuffix(m.Name, "search_comments.sql") {
			migrateTo(t, pool, m.Sequence-1)
		}
	}
	exec(t, pool, `INSERT INTO assets (id, name, mrn, type, providers, metadata, schema, created_by)
		SELECT 't' || n, 'tbl_' || n, 'mrn://asset/table/pg/depot.tbl_' || n, 'Table', '{PostgreSQL}', jsonb_build_object('comment', 'about' || n || 'x'), '{"columns":"[{\"column_name\":\"st\",\"comment\":\"Overdue\"}]"}', 'test' FROM generate_series(1, 600) n`)
	exec(t, pool, `INSERT INTO asset_field_annotations (asset_id, field_path, description) VALUES ('t7', 'st', 'Three means lapsed')`)
	migrateTo(t, pool, 0)

	requireFound(t, pool, map[string]string{"about1x": "tbl_1", "about600x": "tbl_600", "lapsed": "tbl_7"})
	var found int
	require.NoError(t, pool.QueryRow(t.Context(), `SELECT count(*) FROM search_words WHERE words @@ to_tsquery('english', 'overdue & depot')`).Scan(&found))
	require.Equal(t, 600, found)
}
