package postgres_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// A stored event dated ahead of when it came in takes the time it came in, so a later one is the latest again.
func TestRunEventsDatedAheadTakeTheTimeTheyCameIn(t *testing.T) {
	number := numberOf(t, "run_events_dated")
	pool := pgtest.EmptyDB(t)
	migrateTo(t, pool, number-1)
	exec(t, pool, `
		INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ('a', 'nightly', 'mrn://asset/job/openlineage/nightly', 'Job', '{OpenLineage}', 'x');
		INSERT INTO run_history (id, asset_id, run_id, job_namespace, job_name, event_type, event_time, created_at) VALUES
			('ahead', 'a', 'early', 'n', 'j', 'COMPLETE', '2099-01-01Z', '2026-01-01Z'),
			('ahead-too', 'a', 'early', 'n', 'j', 'COMPLETE', '2098-01-01Z', '2026-01-01Z'),
			('real', 'a', 'real', 'n', 'j', 'FAIL', '2026-01-02Z', '2026-01-02Z'),
			('a-little', 'a', 'close', 'n', 'j', 'COMPLETE', '2026-01-01T00:04:00Z', '2026-01-01Z'),
			('late', 'a', 'old', 'n', 'j', 'COMPLETE', '2020-01-01Z', '2026-01-01Z')`)
	up := migrateTo(t, pool, number)[number-1].UpSQL
	want := []string{"close 2026-01-01 00:04", "early 2026-01-01 00:00", "old 2020-01-01 00:00", "real 2026-01-02 00:00"}
	stored := `SELECT run_id || to_char(event_time AT TIME ZONE 'UTC', ' YYYY-MM-DD HH24:MI') FROM run_history ORDER BY run_id`
	assert.Equal(t, want, lines(t, pool, stored))
	exec(t, pool, up)
	assert.Equal(t, want, lines(t, pool, stored), "running it again changes nothing")
}
