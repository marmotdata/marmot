package sqlguard

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// Letters whose capitals take more or fewer bytes stand before a name in quotes. Version 19 of PostgreSQL runs the first three.
func TestReviewNamesWithEscapesAfterAnyLetters(t *testing.T) {
	for _, s := range []string{
		`SELECT 'ɐɐ', U&"pg!005fsleep" UESCAPE '!' (3)`,
		`SELECT 'ɐɐ' AS a, count(*) FROM U&"pg!005fstat_activity" UESCAPE '!'`,
		"SELECT 1 -- ɐɐ\n, U&\"pg!005fsleep\" UESCAPE '!' (3)",
	} {
		assert.Error(t, CheckReadOnly(s), s)
	}
	for _, s := range []string{
		`SELECT "ad" FROM "satis" WHERE "sehir" = 'Kadıköy' AND "yil" = 2026`,
		`SELECT "sınıf", "ad" FROM "satis"`,
		`SELECT "İl", "ad" FROM "satis"`,
	} {
		assert.NoError(t, CheckReadOnly(s), s)
	}
}

// The longest statement with nothing but short strings.
func BenchmarkReviewManyStrings(b *testing.B) {
	s := "SELECT " + strings.Repeat("'',", 6600) + "1"
	for b.Loop() {
		if err := CheckReadOnly(s); err != nil {
			b.Fatal(err)
		}
	}
}
