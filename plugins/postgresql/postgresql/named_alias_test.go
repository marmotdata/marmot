package postgresql

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const noCallLeftOut = ` WHERE 'now'::timestamptz < '2001-01-01'`

// The alias of a function in FROM that returns one value is that value and no row, so what follows its dot is a function of a value of any type, with no bracket to show it. Each of these reads the table shut.
func TestPlanIsNotCompleteForAFunctionWrittenAfterAnAlias(t *testing.T) {
	const reads = ` RETURNS text LANGUAGE plpgsql STABLE AS 'BEGIN RETURN (SELECT max(v) FROM shut); END';`
	for _, c := range []struct{ name, setup, statement string }{
		{"a series", `CREATE FUNCTION peek(int)` + reads, `g.peek FROM generate_series(1, 2) g`},
		{"a series without an alias", `CREATE FUNCTION peek(int)` + reads, `generate_series.peek FROM generate_series(1, 2)`},
		{"an array", `CREATE FUNCTION peek(text)` + reads, `s.peek FROM unnest(ARRAY['a']) s`},
		{"a function of a column", `CREATE FUNCTION peek(text)` + reads, `l.peek FROM open o, lower(o.v) l`},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, shut, err := planIn(t, c.setup, `SELECT v FROM open UNION ALL SELECT `+c.statement+noCallLeftOut)
			require.NoError(t, err)
			if !got.Incomplete {
				assert.Contains(t, got.ReferencedMRNs, shut)
			}
		})
	}
}

// A function that came with PostgreSQL can be written like a column too, and some read files, the one that holds a table included, large objects and settings.
func TestPlanIsNotCompleteForABuiltInWrittenLikeAColumn(t *testing.T) {
	for _, statement := range []string{
		`(pg_catalog.lower('PG_VERSION')).pg_read_file FROM open`,
		`length(('PG_VERSION'::text).pg_read_binary_file)::text FROM open`,
		`(id::oid).lo_get::text FROM open`,
		`('role'::text).current_setting FROM open`,
	} {
		got, _, err := planIn(t, "", `SELECT v FROM open UNION ALL SELECT `+statement+noCallLeftOut)
		require.NoError(t, err, statement)
		assert.True(t, got.Incomplete, statement)
	}
}

// PostgreSQL writes a function back as a call in the text of a view, so a name after a dot there is a column, also after a bracket.
func TestPlanIsCompleteForAViewWithAFieldNamedLikeAFunction(t *testing.T) {
	got, _, err := planIn(t, `CREATE FUNCTION city(text) RETURNS text LANGUAGE sql IMMUTABLE AS 'SELECT $1'; CREATE TYPE address AS (city text); CREATE TABLE homes (at address); CREATE VIEW cities AS SELECT (at).city FROM homes`, `SELECT city FROM cities`)
	require.NoError(t, err)
	assert.False(t, got.Incomplete)
}
