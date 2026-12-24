package sqlguard

import (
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
