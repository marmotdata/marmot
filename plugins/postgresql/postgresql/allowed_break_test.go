package postgresql

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Each column is made in a real PostgreSQL, and every value of tries that it takes has to be in the list given for it, if one is.
func TestNoAllowedValueIsLeftOut(t *testing.T) {
	dsn := os.Getenv("MARMOT_TEST_PG_QUERY_DSN")
	if dsn == "" {
		t.Skip("set MARMOT_TEST_PG_QUERY_DSN to read the columns of a real PostgreSQL")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	require.NoError(t, err)
	defer pool.Close()
	exec := func(s string) {
		t.Helper()
		_, err := pool.Exec(ctx, s)
		require.NoError(t, err, s)
	}
	const in = "allowed_break_test"
	exec(`DROP SCHEMA IF EXISTS ` + in + ` CASCADE; CREATE SCHEMA ` + in)
	defer exec(`DROP SCHEMA ` + in + ` CASCADE`)
	exec(`CREATE COLLATION ` + in + `.any_case (provider = icu, locale = 'und-u-ks-level2', deterministic = false)`)
	exec(`CREATE TYPE ` + in + `.mood AS ENUM ('sad', 'it''s ok', 'a\b', '', 'a, b', 'happy')`)
	exec(`CREATE DOMAIN ` + in + `.short AS text CHECK (VALUE IN ('a', 'b'))`)

	tries := []string{"a", "b", "c", "A", "B", "a ", " a", "", "it's ok", `a\b`, "a, b", "sad", "happy", "1", "2", "01", " 1", "1.2", "1.4", "-1", "true", "false", "{a,b}", "{1}", "2020-01-01", "ab", "NULL"}
	for _, c := range []struct {
		name, column, kind, check string
		want                      []string
	}{
		{"a list", "x", "text", `x IN ('a', 'b')`, []string{"a", "b"}},
		{"a collation that ignores case", "x", "text COLLATE " + in + ".any_case", `x IN ('a', 'b')`, nil},
		{"a value rounded to a whole number", "x", "numeric", `x::integer IN (1, 2)`, nil},
		{"a float rounded to a whole number", "x", "double precision", `x::integer = 1`, nil},
		{"text read as a number", "x", "text", `x::integer IN (1, 2)`, nil},
		{"text read as a big number", "x", "text", `x::bigint = 1`, nil},
		{"a boolean read as a number", "x", "boolean", `x::integer = 1`, nil},
		{"text whose blanks at the end are not counted", "x", "text", `x::bpchar IN ('a', 'b')`, nil},
		{"text cut to its first character", "x", "text", `x::char IN ('a', 'b')`, nil},
		{"text cut to one of varchar", "x", "text", `x::varchar(1) IN ('a', 'b')`, nil},
		{"text cast to varchar", "x", "text", `x::varchar IN ('a', 'b')`, []string{"a", "b"}},
		{"padded", "x", "char(2)", `x IN ('a', 'ab')`, []string{"a", "ab"}},
		{"no text", "x", "text", `x IN ('', 'a')`, []string{"", "a"}},
		{"NULL in the list", "x", "text", `x IN ('a', NULL)`, nil},
		{"NULL in an array", "x", "text", `x = ANY ('{a,NULL}')`, nil},
		{"or no value", "x", "text", `x IS NULL OR x IN ('a', 'b')`, nil},
		{"not", "x", "text", `x NOT IN ('a', 'b')`, nil},
		{"not a whole", "x", "text", `NOT (x = 'a')`, nil},
		{"is not false", "x", "text", `(x IN ('a', 'b')) IS NOT FALSE`, nil},
		{"or with a list", "x", "text", `x IN ('a', 'b') OR x = 'c'`, []string{"a", "b", "c"}},
		{"or with another test", "x", "text", `x = 'a' OR length(x) = 1`, nil},
		{"and", "x", "text", `x IN ('a', 'b') AND x <> 'b'`, nil},
		{"a function", "x", "text", `lower(x) IN ('a', 'b')`, nil},
		{"a function called like the column", "lower", "text", `lower("lower") = 'a'`, nil},
		{"a pattern", "x", "text", `x LIKE 'a'`, nil},
		{"two put together", "x", "text", `x = 'a' || 'b'`, nil},
		{"a shorter constant", "x", "text", `x = 'abc'::varchar(2)`, nil},
		{"a collation in the check", "x", "text", `x = 'a' COLLATE ` + in + `.any_case`, nil},
		{"part of an array", "x", "text[]", `'a' = ANY (x)`, nil},
		{"the first of an array", "x", "text[]", `x[1] = 'a'`, nil},
		{"whole numbers", "x", "integer", `x IN (-1, 2)`, []string{"-1", "2"}},
		{"a sum", "x", "integer", `x + 0 = 1`, nil},
		{"a range", "x", "integer", `x BETWEEN 1 AND 2`, nil},
		{"a column called ANY", "ANY", "text", `"ANY" IN ('a', 'b')`, []string{"a", "b"}},
		{"a column called CHECK", "CHECK", "text", `"CHECK" = 'a' OR "CHECK" = 'b'`, []string{"a", "b"}},
		{"a column called NULL", "NULL", "text", `"NULL" = 'a' OR NULL`, nil},
		{"a quoted name with a quote", `o"dd )`, "text", `"o""dd )" IN ('a', 'b')`, []string{"a", "b"}},
		{"unusual values", "x", "text", `x IN ('it''s ok', 'a\b', 'a, b', 'x)', 'ARRAY[', '::text')`, []string{"it's ok", `a\b`, "a, b", "x)", "ARRAY[", "::text"}},
		{"an enum", "x", in + ".mood", `true`, []string{"sad", "it's ok", `a\b`, "", "a, b", "happy"}},
		{"an enum and a list", "x", in + ".mood", `x IN ('sad')`, []string{"sad", "it's ok", `a\b`, "", "a, b", "happy"}},
		{"an enum as text", "x", in + ".mood", `x::text IN ('sad', 'happy')`, []string{"sad", "happy"}},
		{"enums", "x", in + ".mood[]", `true`, nil},
		{"a domain", "x", in + ".short", `true`, nil},
		{"not enforced", "x", "text", "", nil},
		{"two lists", "x", "text", `x IN ('a', 'b', 'c')) CHECK (x IN ('a', 'b')`, []string{"a", "b"}},
		{"a value whose blanks a cast takes off", "x", "text", `x IN ('a '::bpchar, 'b')`, nil},
		{"a value a cast rounds", "x", "integer", `x = 1.5::integer`, nil},
		{"a date", "x", "date", `x IN ('2020-01-01')`, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			column := `"` + strings.ReplaceAll(c.column, `"`, `""`) + `"`
			exec(`DROP TABLE IF EXISTS ` + in + `.t`)
			check := ""
			if c.check != "" {
				check = " CHECK (" + c.check + ")"
			}
			exec(fmt.Sprintf("SET search_path = pg_catalog; CREATE TABLE %s.t (%s %s%s)", in, column, c.kind, check))
			columns, err := (&Source{pool: pool}).getBulkColumnInfo(ctx, []struct{ schema, table string }{{in, "t"}})
			require.NoError(t, err)
			list, _ := columns[in+".t"][0].(map[string]any)["allowed_values"].([]string)
			assert.Equal(t, c.want, list)
			if list == nil {
				return
			}
			for _, v := range tries {
				var kept string
				err := pool.QueryRow(ctx, fmt.Sprintf(`INSERT INTO %s.t VALUES ('%s') RETURNING %s::text`, in, strings.ReplaceAll(v, "'", "''"), column)).Scan(&kept)
				if err == nil && !slices.Contains(list, kept) {
					t.Errorf("the column took %q, which is not in %q", kept, list)
				}
			}
		})
	}
}

// A foreign partition holds what its server holds: PostgreSQL does not enforce the constraint it inherits.
func TestAPartitionedTableWithAForeignPartitionDeclaresNothing(t *testing.T) {
	dsn := os.Getenv("MARMOT_TEST_PG_QUERY_DSN")
	if dsn == "" {
		t.Skip("set MARMOT_TEST_PG_QUERY_DSN to read the columns of a real PostgreSQL")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	require.NoError(t, err)
	defer pool.Close()
	// A database of its own, since an extension belongs to the whole of one
	const own = "allowed_break_foreign"
	_, err = pool.Exec(ctx, `DROP DATABASE IF EXISTS `+own)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `CREATE DATABASE `+own)
	require.NoError(t, err)
	defer pool.Exec(ctx, `DROP DATABASE `+own) //nolint:errcheck // the next run drops it
	config := pool.Config()
	config.ConnConfig.Database = own
	there, err := pgxpool.NewWithConfig(ctx, config)
	require.NoError(t, err)
	defer there.Close()
	_, err = there.Exec(ctx, `CREATE EXTENSION file_fdw; CREATE SERVER allowed_break FOREIGN DATA WRAPPER file_fdw;
		CREATE TABLE p (k int, s text CHECK (s IN ('a', 'b'))) PARTITION BY LIST (k);
		CREATE FOREIGN TABLE f PARTITION OF p FOR VALUES IN (1) SERVER allowed_break OPTIONS (program 'printf "1,zzz\n"', format 'csv');
		CREATE TABLE whole (k int, s text CHECK (s IN ('a', 'b'))) PARTITION BY LIST (k);
		CREATE TABLE part PARTITION OF whole FOR VALUES IN (1)`)
	require.NoError(t, err)
	var s string
	require.NoError(t, there.QueryRow(ctx, `SELECT s FROM p`).Scan(&s))
	require.Equal(t, "zzz", s, "a query of the table gives a value its constraint does not allow")
	columns, err := (&Source{pool: there}).getBulkColumnInfo(ctx, []struct{ schema, table string }{{"public", "p"}, {"public", "f"}, {"public", "whole"}})
	require.NoError(t, err)
	for table, want := range map[string][]string{"p": nil, "f": nil, "whole": {"a", "b"}} {
		list, _ := columns["public."+table][1].(map[string]any)["allowed_values"].([]string)
		assert.Equal(t, want, list, table)
	}
}
