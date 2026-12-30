package postgresql

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// PostgreSQL takes (x).f for f(x) whatever the type of x is, so a function of one argument of any type can be written like a column of a value in brackets or of an element of an array. Each of these reads the table shut.
func TestPlanIsNotCompleteForAFunctionWrittenAfterAValue(t *testing.T) {
	const (
		reads   = ` RETURNS text LANGUAGE plpgsql STABLE AS 'BEGIN RETURN (SELECT max(v) FROM shut); END';`
		both    = `SELECT v FROM open UNION ALL SELECT `
		leftOut = ` WHERE 'now'::timestamptz < '2001-01-01'`
	)
	for _, c := range []struct{ name, setup, statement string }{
		{"a column", `CREATE FUNCTION peek(text)` + reads, both + `(v).peek FROM open` + leftOut},
		{"a column of a named table", `CREATE FUNCTION peek(text)` + reads, both + `(o.v).peek FROM open o` + leftOut},
		{"a number that becomes a longer one", `CREATE FUNCTION peek(bigint)` + reads, both + `(id).peek FROM open` + leftOut},
		{"a string", `CREATE FUNCTION peek(text)` + reads, both + `('x'::text).peek FROM open` + leftOut},
		{"an element of an array", `CREATE FUNCTION peek(int)` + reads + `CREATE TABLE lists (a int[]);`, both + `lists.a[1].peek FROM lists` + leftOut},
		{"an array", `CREATE FUNCTION peek(int[])` + reads + `CREATE TABLE lists (a int[]);`, both + `(a).peek FROM lists` + leftOut},
		{"a field of a row", `CREATE FUNCTION peek(int)` + reads + `CREATE TYPE pair AS (n int); CREATE TABLE held (x pair);`, both + `(x).n.peek FROM held` + leftOut},
		{"rows that become text one by one", `CREATE CAST (open AS text) WITH INOUT AS IMPLICIT; CREATE FUNCTION peek(text[])` + reads + `CREATE TABLE lists (a open[]);`, both + `(a).peek FROM lists` + leftOut},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, shut, err := planIn(t, c.setup, c.statement)
			require.NoError(t, err)
			if !got.Incomplete {
				assert.Contains(t, got.ReferencedMRNs, shut)
			}
		})
	}
}

// The index functions of pgvector are not used to sort or to group, and some are for a type that came with PostgreSQL. This has nothing to show on a server without the extension.
func TestPlanIsCompleteBesidePgvector(t *testing.T) {
	got, _, err := planIn(t, `DO $$ BEGIN IF EXISTS (SELECT FROM pg_available_extensions WHERE name = 'vector') THEN CREATE EXTENSION vector; END IF; END $$`, `SELECT v FROM open ORDER BY v`)
	require.NoError(t, err)
	assert.False(t, got.Incomplete)
}
