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
	// 10 twice and 14: two of three rows, one of two values, and 10 is at the end of a run
	require.Equal(t, []int64{3, 2, 2, 1, 1, 3, 0, 3, 1}, ask(sql.Match(join([]string{"n"}, []string{"the \"no\""}), AsIs), 9))
	// 7 is not 007 and AB not " ab"
	require.Equal(t, []int64{3, 0, 3, 0, 0, 0, 0, 0, 0}, ask(sql.Match(join([]string{"code"}, []string{"code"}), AsIs), 9))
	require.Equal(t, []int64{3, 2, 3, 2, 0, 0, 0, 0, 0}, ask(sql.Match(join([]string{"code"}, []string{"code"}), AsText), 9))
	// Shop 1 has the lines 1 and 2, shop 2 the lines 1 and 5
	require.Equal(t, []int64{4, 3, 4, 3, 3, 0, 0, 0, 0}, ask(sql.Match(join([]string{"shop", "line"}, []string{"shop", "line"}), AsIs), 9))
	// The furthest apart that two numbers can be, and codes that count up behind letters
	_, err = db.Exec(t.Context(), `
		UPDATE "a b"."it's" SET "the ""no""" = 9223372036854775807 WHERE code = 'x';
		UPDATE "a b"."it's" SET "the ""no""" = -9223372036854775808 WHERE code = '007';
		INSERT INTO "a b"."it's" (code) SELECT 'B-' || i FROM generate_series(8, 12) i;
		INSERT INTO "a b".child (code) SELECT 'B-' || i FROM generate_series(9, 11) i;`)
	require.NoError(t, err)
	require.Equal(t, []int64{3, 0, 2, 0, 0, 3, 1, 1, 1}, ask(sql.Match(join([]string{"n"}, []string{"the \"no\""}), AsIs), 9))
	require.Equal(t, []int64{6, 3, 6, 3, 3, 0, 0, 0, 0}, ask(sql.Match(join([]string{"code"}, []string{"code"}), AsIs), 9))
	// A number in the middle: 1/25 to 4/25
	_, err = db.Exec(t.Context(), `
		TRUNCATE "a b"."it's", "a b".child;
		INSERT INTO "a b"."it's" (code) SELECT i || '/25' FROM generate_series(1, 4) i UNION ALL SELECT 'x9y';
		INSERT INTO "a b".child (code) SELECT code FROM "a b"."it's"`)
	require.NoError(t, err)
	require.Equal(t, []int64{5, 5, 5, 5, 4, 0, 0, 0, 0}, ask(sql.Match(join([]string{"code"}, []string{"code"}), AsIs), 9))
	// Rooms 101 to 103 and 201 to 203, and zones A to C, of which the last is not used
	_, err = db.Exec(t.Context(), `
		TRUNCATE "a b"."it's", "a b".child;
		INSERT INTO "a b"."it's" SELECT f * 100 + r, chr(64 + (f - 1) * 3 + r) FROM generate_series(1, 2) f, generate_series(1, 3) r;
		INSERT INTO "a b".child (n, code) SELECT "the ""no""", code FROM "a b"."it's" WHERE code < 'F'`)
	require.NoError(t, err)
	require.Equal(t, []int64{5, 5, 5, 5, 5, 6, 1, 5, 1}, ask(sql.Match(join([]string{"n"}, []string{"the \"no\""}), AsIs), 9))
	require.Equal(t, []int64{5, 5, 5, 5, 5, 0, 0, 0, 0}, ask(sql.Match(join([]string{"code"}, []string{"code"}), AsIs), 9))
	// An empty table, and the six numbers of the other
	_, err = db.Exec(t.Context(), `TRUNCATE "a b".child`)
	require.NoError(t, err)
	require.Equal(t, []int64{0, 0, 0, 0, 0, 6, 0, 0, 0}, ask(sql.Match(join([]string{"n"}, []string{"the \"no\""}), AsIs), 9))
}
