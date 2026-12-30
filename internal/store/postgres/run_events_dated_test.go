package postgres_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// A stored run with an event dated ahead of when it came in counts from the time it came in, with all its events moved by one amount and the dates they were sent with kept.
func TestRunEventsDatedAheadTakeTheTimeTheyCameIn(t *testing.T) {
	number := numberOf(t, "run_events_dated")
	pool := pgtest.EmptyDB(t)
	migrateTo(t, pool, number-1)
	exec(t, pool, `
		SET TIME ZONE 'Europe/Berlin';
		INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ('a', 'nightly', 'mrn://asset/job/openlineage/nightly', 'Job', '{OpenLineage}', 'x');
		INSERT INTO run_history (id, asset_id, run_id, job_namespace, job_name, event_type, event_time, created_at) VALUES
			('1', 'a', 'early', 'n', 'j', 'START', '2099-07-01T10:00:00Z', '2026-01-01T10:00:01Z'),
			('2', 'a', 'early', 'n', 'j', 'RUNNING', '2099-07-01T10:00:20Z', '2026-01-01T10:00:20Z'),
			('3', 'a', 'early', 'n', 'j', 'RUNNING', '2099-07-01T10:00:40Z', '2026-01-01T10:00:40Z'),
			('4', 'a', 'early', 'n', 'j', 'COMPLETE', '2099-07-01T10:01:00Z', '2026-01-01T10:01:00Z'),
			('5', 'a', 'edge', 'n', 'j', 'START', '2026-01-01T10:04:59Z', '2026-01-01T10:00:00Z'),
			('6', 'a', 'edge', 'n', 'j', 'COMPLETE', '2026-01-01T10:05:09Z', '2026-01-01T10:00:08Z'),
			('7', 'a', 'real', 'n', 'j', 'FAIL', '2026-01-02Z', '2026-01-02Z'),
			('8', 'a', 'close', 'n', 'j', 'COMPLETE', '2026-01-01T00:04:00Z', '2026-01-01Z'),
			('9', 'a', 'old', 'n', 'j', 'COMPLETE', '2020-01-01Z', '2026-01-01Z')`)
	all := `SELECT id || to_char(event_time AT TIME ZONE 'UTC', ' YYYY-MM-DD HH24:MI:SS') FROM run_history ORDER BY id`
	before := lines(t, pool, all)
	step := migrateTo(t, pool, number)[number-1]
	want := []string{
		"1 2026-01-01 10:00:00", "2 2026-01-01 10:00:20", "3 2026-01-01 10:00:40", "4 2026-01-01 10:01:00",
		"5 2026-01-01 09:59:58", "6 2026-01-01 10:00:08", "7 2026-01-02 00:00:00", "8 2026-01-01 00:04:00", "9 2020-01-01 00:00:00",
	}
	assert.Equal(t, want, lines(t, pool, all))
	sent := `SELECT id || to_char(sent_time AT TIME ZONE 'UTC', ' YYYY-MM-DD HH24:MI:SS') FROM run_history WHERE sent_time IS NOT NULL ORDER BY id`
	assert.Equal(t, before[:6], lines(t, pool, sent))
	exec(t, pool, step.UpSQL)
	assert.Equal(t, want, lines(t, pool, all), "running it again changes nothing")
	exec(t, pool, step.DownSQL)
	assert.Equal(t, before, lines(t, pool, all))
	exec(t, pool, step.UpSQL)
	assert.Equal(t, want, lines(t, pool, all))
}
