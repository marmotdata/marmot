package sqlguard

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// Comments that a dialect ends later than the check does, so that what the check takes for a string is run.
func TestReviewCommentsThatEndElsewhere(t *testing.T) {
	for name, s := range map[string]string{
		// PostgreSQL, SQL Server, DuckDB, Redshift and Databricks nest comments, and take the second /* for the start of one
		"nested, sharing a star":            "SELECT 1 /* a /*/, ' */ */, pg_sleep(5) -- '",
		"nested, sharing a star, and write": "WITH x AS (SELECT 1 AS a) SELECT 1 AS b /* /*/, ' */ */ INSERT INTO t SELECT 1 -- '",
		// Spark's grammar: SIMPLE_COMMENT : '--' ('\\\n' | ~[\r\n])*
		"a line that goes on after a backslash": "WITH x AS (SELECT 1 AS a) -- \\\n '\nINSERT INTO t SELECT a FROM x -- '",
		// Spark, Calcite and MySQL read what a hint holds as code, where a string can hold the end of the comment
		"a string in a hint": "WITH x AS (SELECT /*+ foo(' */ 1 AS a) SELECT ') */ 1 AS a) INSERT INTO t SELECT a FROM x -- '",
		// ClickHouse and DuckDB read a blank outside ASCII as a blank, so the dollars after it begin a string
		"dollars after a blank outside ASCII": "SELECT 1,\u00a0$$ ' $$, sleep(1) -- '",
	} {
		assert.Error(t, CheckReadOnly(s), name)
	}
}
