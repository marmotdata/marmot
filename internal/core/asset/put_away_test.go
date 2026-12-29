package asset

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// A new table about assets is either put away with one or named with the reason why nothing of it is lost.
func TestEveryTableAboutAnAssetIsPutAwayOrLetGo(t *testing.T) {
	db := pgtest.TempDB(t)
	rows, err := db.Query(t.Context(), `
		WITH RECURSIVE hangs AS (SELECT 'assets'::regclass AS t
			UNION SELECT c.conrelid FROM pg_constraint c JOIN hangs ON c.confrelid = hangs.t WHERE c.contype = 'f' AND c.confdeltype = 'c')
		SELECT DISTINCT t::text FROM (SELECT t FROM hangs UNION SELECT conrelid FROM pg_constraint WHERE contype = 'f' AND confrelid = 'assets'::regclass) a
		WHERE t <> 'assets'::regclass ORDER BY 1`)
	require.NoError(t, err)
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	require.NotEmpty(t, tables)
	kept := map[string]bool{}
	for _, k := range keptTables {
		kept[k.name] = true
	}
	for _, table := range tables {
		assert.True(t, kept[table] || letGo[table] != "", "%s hangs on an asset: name it in keptTables or, with the reason, in letGo", table)
	}
	for table := range letGo {
		assert.Contains(t, tables, table, "it no longer hangs on an asset")
		assert.False(t, kept[table], table)
	}
	for table := range marks {
		assert.True(t, kept[table], table)
	}
}

func TestAnEditIsTheSameInSQLAndInGo(t *testing.T) {
	db := pgtest.TempDB(t)
	for _, tc := range []struct {
		writer, kind string
		edit         bool
	}{
		{"ui", "", true},
		{"api:user:ana", "", true},
		{"api:user:ana", "Table", false},
		{"api:service_account:tagger", "", true},
		{"api:service_account:tagger", "Table", false},
		{"run:p/postgresql#user:ana", "", false},
		{"legacy", "", false},
	} {
		var inSQL bool
		require.NoError(t, db.QueryRow(t.Context(), `SELECT `+edits+` FROM (SELECT $1::text AS writer, jsonb_build_object('type', $2::text) AS fields) c`, tc.writer, tc.kind).Scan(&inSQL))
		assert.Equal(t, tc.edit, inSQL, "in SQL, %s with type %q", tc.writer, tc.kind)
		assert.Equal(t, tc.edit, isEdit(tc.writer, ContributionFields{Type: tc.kind}), "in Go, %s with type %q", tc.writer, tc.kind)
	}
}
