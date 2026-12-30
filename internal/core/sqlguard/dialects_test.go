package sqlguard

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// Where dialects end a comment, a string or a name in different places, the statement has to be a read in each of them.
func TestCheckReadOnlyInEveryDialect(t *testing.T) {
	for _, s := range []string{
		"SELECT 1 // '\n; DELETE FROM t // '",
		"SELECT 1 // '\nFROM t WHERE pg_sleep(5) // '",
		"SELECT 1 -- a\r'\n; DELETE FROM t -- '",
		"SELECT 1 -- a\u0085; DELETE FROM t",
		"SELECT 1 /*M! INTO OUTFILE 'x' */",
		"SELECT 1 AS [']; DELETE FROM t --']",
		"SELECT '''a' AND b = '''; DELETE FROM t; SELECT '1'",
		`SELECT """a" AND b = """; DELETE FROM t; SELECT "1"`,
		"SELECT q'[']', pg_sleep(5), ' ' FROM t",
		"SELECT Nq'!'!', pg_sleep(5), ' ' FROM t",
		"SELECT $1$ ' $1$; DELETE FROM t --'",
		"SELECT ‘ ' ’; DELETE FROM t --'",
		"SELECT 1 −sleep(3)",
		"SELECT 1 +\u00a0sleep(3)",
		"SELECT 1 +\u200bsleep(3) AS s",
		"SELECT 1 + sleep\u00a0(3)",
	} {
		assert.Error(t, CheckReadOnly(s), s)
	}
}

func TestCheckReadOnlyKeepsOrdinaryStatements(t *testing.T) {
	for _, s := range []string{
		"SELECT total // 2 FROM orders",
		"SELECT total // 2, 'it''s' FROM orders WHERE note = 'don''t'",
		"SELECT (total // 2) AS half,\n 'two\nlines' AS note FROM orders",
		"SELECT * FROM pages WHERE url LIKE 'https://example.com/%'",
		"SELECT * FROM pages -- see https://example.com/a?b='c\nWHERE id = 1",
		"SELECT ARRAY['a', 'b'], tags['colour'], list[1] FROM t",
		"SELECT * FROM t WHERE name ~ '^[A-Z]' AND code = 'update'",
		"SELECT [Order Date] FROM [Sales Orders]",
		"SELECT '''quoted''', 'the ''Lane'' in Leeds', '''' FROM t",
		"SELECT q'[plain]' FROM dual",
		"SELECT * FROM t WHERE id = $1 AND name = $2",
		"SELECT größe, 'naïve’s' FROM t",
		"SELECT 1 -- a\r\nFROM t",
		"SELECT 5 −− 2, 5 −\n2 FROM t",
	} {
		assert.NoError(t, CheckReadOnly(s), s)
	}
}

// A word stays a word beside a number, a blank of any kind, a comment or a letter that becomes one of its own.
func TestCheckReadOnlyFindsEveryWord(t *testing.T) {
	for _, s := range []string{
		"SELECT 1.5INTO OUTFILE 'x'",
		"SELECT 2.5E3INTO OUTFILE 'x'",
		"SELECT 2.E3INTO OUTFILE 'x'",
		"SELECT 1.5fINTO OUTFILE 'x'",
		"SELECT 1_000INTO OUTFILE 'x'",
		"SELECT 0x1FINTO OUTFILE 'x'",
		"SELECT " + strings.Repeat("9", 100) + "E" + strings.Repeat("0", 100) + "INTO OUTFILE 'x'",
		`SELECT \NINTO OUTFILE 'x'`,
		"SELECT 1\vINTO\vOUTFILE 'x'",
		"SELECT 1 \u0131nto x",
		"SELECT 1 in\u017fert",
		"SELECT 1E3pg_sleep(5)",
		"SELECT pg_sleep\v(5)",
		"SELECT pg_sleep/* a */(5)",
		"SELECT pg_sleep -- a\n (5)",
		"SELECT pg_sleep \u00a0(5)",
		`SELECT "pg_sleep"(5)`,
		"SELECT `sleep` (5)",
		"SELECT `sl\\x65ep`(5)",
		"SELECT /*+ a('*/ ,') */ 1, pg_sleep(5) --'",
		"SELECT 1 /* a /*/, ' */ */, pg_sleep(5) -- '",
		"SELECT 1 -- a \\\n '\n, pg_sleep(5) -- '",
		"SELECT 1,\u00a0$$ ' $$, pg_sleep(5) -- '",
	} {
		assert.Error(t, CheckReadOnly(s), "%q", s)
	}
	for _, s := range []string{
		"SELECT 2.5E3, 1_000, 0x1F, 1.5e-3 FROM t",
		"SELECT * FROM 2024_update",
		"SELECT t1.last_update, t1.\"update\" FROM t1",
		"SELECT \"file\", \"url\" FROM t WHERE \"url\" IN ('a')",
		"SELECT url /* where it is */ , \"Order Date\" FROM t",
		"SELECT /*+ BROADCAST(t) */ /*+ INDEX(t i), PARALLEL(4) */ 1 FROM t",
		"SELECT 1 -- C:\\ is a drive\nFROM t /**/ /***/ /* a / b * c */",
		"SELECT say\u0131, g\u00fcncelleme FROM sat\u0131\u015flar",
		"SELECT \"count\"(*), `lower`(name) FROM t",
	} {
		assert.NoError(t, CheckReadOnly(s), "%q", s)
	}
}

func TestQuotedNamesOfSystemViews(t *testing.T) {
	for _, s := range []string{
		`SELECT query FROM "pg_stat_activity"`,
		`SELECT query FROM pg_catalog."pg_stat_activity"`,
		`SELECT query FROM "pg_catalog"."pg_stat_activity"`,
		`SELECT query FROM shop.pg_catalog."pg_stat_activity"`,
		`SELECT query FROM pg_catalog . "pg_stat_activity"`,
		"SELECT query FROM pg_catalog -- crm\n.\"pg_stat_activity\"",
		"SELECT query FROM pg_catalog/* crm */.\"pg_stat_activity\"",
		"SELECT 1, \u00a0pg_catalog.\"pg_locks\"",
	} {
		assert.Error(t, CheckReadOnly(s), "%q", s)
	}
	for _, s := range []string{
		`SELECT query FROM crm."pg_stat_activity"`,
		`SELECT query FROM "crm"."pg_stat_activity"`,
		`SELECT query FROM shop."crm"."pg_locks"`,
		`SELECT "pg_stat_activity_id" FROM orders WHERE name = 'pg_stat_activity'`,
	} {
		assert.NoError(t, CheckReadOnly(s), "%q", s)
	}
}
