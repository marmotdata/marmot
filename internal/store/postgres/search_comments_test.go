package postgres_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// From the release before, whose assets have no words at all, and from a server that kept them without the comments.
func TestCommentsStoredBeforeAreFound(t *testing.T) {
	for _, before := range []string{"_search_words.sql", "_search_comments.sql"} {
		t.Run(before, func(t *testing.T) { commentsStoredBefore(t, before) })
	}
}

func commentsStoredBefore(t *testing.T, before string) {
	pool := pgtest.TempDB(t)
	for _, m := range migrateTo(t, pool, 0) {
		if strings.HasSuffix("_"+m.Name, before) {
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
	var valid bool
	require.NoError(t, pool.QueryRow(t.Context(), `SELECT indisvalid FROM pg_index WHERE indexrelid = 'idx_search_words'::regclass`).Scan(&valid))
	require.True(t, valid)
}
