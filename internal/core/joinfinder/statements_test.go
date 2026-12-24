package joinfinder

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestPostgresCounts(t *testing.T) {
	db := pgtest.TempDB(t)
	_, err := db.Exec(t.Context(), `
		CREATE SCHEMA "a b";
		CREATE TABLE "a b"."it's" ("the ""no""" bigint, code text, shop integer, line integer);
		INSERT INTO "a b"."it's" VALUES (10, '007', 1, 1), (12, ' ab', 1, 2), (13, 'x', 2, 1), (NULL, '', 2, 5);
		CREATE TABLE "a b".child (n integer, code text, shop integer, line integer);
		INSERT INTO "a b".child VALUES (10, '7', 1, 1), (10, 'AB', 1, 2), (14, 'y', 2, 1), (NULL, '', 2, 3), (NULL, NULL, NULL, 1);`)
	require.NoError(t, err)
	columns := []Column{{"the \"no\"", "bigint"}, {"code", "text"}, {"shop", "integer"}, {"line", "integer"}}
	parent := &Table{Schema: "a b", Name: "it's", Columns: columns}
	child := &Table{Schema: "a b", Name: "child", Columns: append([]Column{{"n", "integer"}}, columns[1:]...)}
	sql := Postgres{Quote: func(n string) string { return pgx.Identifier{n}.Sanitize() }, From: func(t *Table) string { return pgx.Identifier{t.Schema, t.Name}.Sanitize() }}
	ask := func(statement string, n int) []int64 {
		rows, err := db.Query(t.Context(), statement)
		require.NoError(t, err, statement)
		got, err := pgx.CollectExactlyOneRow(rows, func(row pgx.CollectableRow) ([]int64, error) {
			out := make([]int64, n)
			to := make([]any, n)
			for i := range out {
				to[i] = &out[i]
			}
			return out, row.Scan(to...)
		})
		require.NoError(t, err, statement)
		return got
	}

	require.Equal(t, []int64{4, 3, 3, 3, 3}, ask(sql.Hold(parent, []string{"the \"no\"", "code"}), 5))
	join := func(from, to []string) Join {
		return Join{From: child, To: parent, FromColumns: from, ToColumns: to}
	}
	// 10 twice and 14: two of three rows, one of two values, and 10, 12 and 13 out of 10 to 14
	require.Equal(t, []int64{3, 2, 2, 1, 5, 3}, ask(sql.Match(join([]string{"n"}, []string{"the \"no\""}), AsIs), 6))
	// 7 is not 007 and AB not " ab"
	require.Equal(t, []int64{3, 0, 3, 0, 1, 1}, ask(sql.Match(join([]string{"code"}, []string{"code"}), AsIs), 6))
	require.Equal(t, []int64{3, 2, 3, 2, 1, 1}, ask(sql.Match(join([]string{"code"}, []string{"code"}), AsText), 6))
	// Lines 1 to 3 of two shops, of which the parent has three
	require.Equal(t, []int64{4, 3, 4, 3, 6, 3}, ask(sql.Match(join([]string{"shop", "line"}, []string{"shop", "line"}), AsIs), 6))
	// An empty table
	_, err = db.Exec(t.Context(), `TRUNCATE "a b".child`)
	require.NoError(t, err)
	require.Equal(t, []int64{0, 0, 0, 0, 0, 0}, ask(sql.Match(join([]string{"n"}, []string{"the \"no\""}), AsIs), 6))
}
