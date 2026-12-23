package postgres_test

import (
	"testing"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestTesterTheMigrationsForBreakGlassAndStopGoDownAndUpAgain(t *testing.T) {
	pool := pgtest.EmptyDB(t)
	migrateTo(t, pool, 121)
	before := catalog(t, pool)
	migrateTo(t, pool, 0)
	after := catalog(t, pool)
	migrateTo(t, pool, 121)
	requireSameCatalog(t, before, catalog(t, pool), "down")
	migrateTo(t, pool, 0)
	requireSameCatalog(t, after, catalog(t, pool), "up again")
}
