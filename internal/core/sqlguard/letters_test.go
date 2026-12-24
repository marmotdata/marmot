package sqlguard

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// Letters whose capitals or small letters take more or fewer bytes (İ, ı, ß, ɐ) must neither hide what follows them nor have an ordinary statement refused.
func TestLettersThatChangeTheirLength(t *testing.T) {
	for _, letters := range []string{"İİİİ", "ıııı", "ßßßß", "ẞẞẞẞ", "ɐɐɐɐ", "ſſſſ", "ŉŉŉŉ", "ΐΐΐΐ", "KKKK"} {
		for _, before := range []string{"SELECT '" + letters + "', ", "SELECT 1 AS " + letters + ", ", "SELECT \"" + letters + "\", ", "/* " + letters + " */ SELECT ", "-- " + letters + "\nSELECT "} {
			for _, s := range []string{`U&"pg!005fsleep" UESCAPE '!' (3)`, `u&"a"`, `"pg_sleep"(3)`, "pg_sleep(3)", "1.5e3pg_sleep(3)", "1; DROP TABLE t", "1 INTO t", `* FROM "pg_stat_activity"`, "pg_drop_replication_slot('a')", "pg_logical_emit_message(true, 'a', 'b')", "pg_stat_reset()", "pg_stat_reset_shared('io')"} {
				assert.Error(t, CheckReadOnly(before+s), before+s)
			}
			for _, s := range []string{`"yil" FROM "satis" WHERE "yil" = 2026`, `menu&"mask" FROM orders`, letters + `u&"mask" FROM orders`, `* FROM "public"."pg_stat_activity"`, "2.5e3 * total FROM orders"} {
				assert.NoError(t, CheckReadOnly(before+s), before+s)
			}
		}
	}
	for _, s := range []string{
		`SELECT "sehir", sum("tutar") FROM "satis" WHERE "sehir" = 'Kadıköy' AND "yil" = 2026 GROUP BY "sehir"`,
		`SELECT "straße", "größe" FROM "häuser" WHERE "straße" = 'Große Straße' AND "nr" = 7`,
	} {
		assert.NoError(t, CheckReadOnly(s), s)
	}
}

// Checking a statement takes time in proportion to its length.
func TestLongStatementsAreCheckedQuickly(t *testing.T) {
	for _, piece := range []string{"'',", `"a",`, `u&'',`, "ɐ,", "a.b,"} {
		s := "SELECT " + strings.Repeat(piece, (MaxStatementBytes-10)/len(piece)) + "1"
		start := time.Now()
		assert.NoError(t, CheckReadOnly(s), piece)
		assert.Less(t, time.Since(start), 200*time.Millisecond, piece)
	}
}
