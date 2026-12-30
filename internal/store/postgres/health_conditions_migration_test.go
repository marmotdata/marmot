package postgres_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// A database that kept what Grafana said before Kubernetes was read keeps it, and comes out as a new one does.
func TestHealthConditionsOnADatabaseWithStatements(t *testing.T) {
	number := numberOf(t, "health_conditions")
	fresh, old := pgtest.EmptyDB(t), pgtest.EmptyDB(t)
	migrateTo(t, fresh, number)
	migrateTo(t, old, numberOf(t, "health_statements"))
	before := catalog(t, old)
	exec(t, old, `
		INSERT INTO health_reads (source, provider, read_at) VALUES ('graphs', 'grafana', '2026-01-01Z');
		INSERT INTO health_statements (source, fingerprint, code, name, since, read_at) VALUES ('graphs', 'f', 'alert_firing', 'Down', '2026-01-01Z', '2026-01-01Z')`)
	step := migrateTo(t, old, number)[number-1]
	requireSameCatalog(t, catalog(t, fresh), catalog(t, old), "after the migration")
	kept := `SELECT s.name || ' ' || s.since_known || ' ' || r.not_read::text || ' ' || (r.settings IS NULL) FROM health_statements s JOIN health_reads r USING (source)`
	assert.Equal(t, []string{"Down true {} true"}, lines(t, old, kept))
	// What the previous release writes while it still runs
	exec(t, old, `INSERT INTO health_statements (source, fingerprint, way, code, name, quote, since, read_at) VALUES ('graphs', 'g', 'watched', 'alert_firing', 'Slow', '', '2026-01-01Z', '2026-01-01Z')`)
	exec(t, old, step.UpSQL)
	requireSameCatalog(t, catalog(t, fresh), catalog(t, old), "running it again changes nothing")
	exec(t, old, step.DownSQL)
	got := catalog(t, old)
	for _, part := range []string{"relations", "columns", "constraints", "indexes"} {
		health := func(all []string) (out []string) {
			for _, l := range all {
				if strings.Contains(l, "health_") {
					out = append(out, l)
				}
			}
			return out
		}
		assert.Equal(t, health(before[part]), health(got[part]), part)
	}
}
