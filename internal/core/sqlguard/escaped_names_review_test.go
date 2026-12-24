package sqlguard

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// PostgreSQL reads U&"pg!005fsleep" UESCAPE '!' as pg_sleep, and calls it when a bracket follows, with or without a blank. Version 19 reads every one of these.
func TestReviewNamesWithEscapes(t *testing.T) {
	for _, s := range []string{
		`SELECT U&"pg!005fsleep" UESCAPE '!' (3)`,
		`SELECT U&"pg!005fsleep" UESCAPE '!'(3)`,
		`SELECT u&"pg!005fsleep" uescape '!' (3)`,
		`SELECT U&"pg_sleep" UESCAPE '!' (3)`,
		`SELECT pg_catalog.U&"pg!005fsleep" UESCAPE '!' (3)`,
		`SELECT count(*) FROM U&"pg\005fcatalog"."pg_stat_activity"`,
		`SELECT count(*) FROM pg_catalog.U&"pg\005fstat_activity"`,
		`SELECT count(*) FROM U&"pg!005fstat_activity" UESCAPE '!'`,
	} {
		assert.Error(t, CheckReadOnly(s), s)
	}
	for _, s := range []string{
		`SELECT menu&"mask" FROM orders`,
		`SELECT u & "mask" FROM orders u`,
		`SELECT count(*) FROM "public"."pg_stat_activity"`,
	} {
		assert.NoError(t, CheckReadOnly(s), s)
	}
}
