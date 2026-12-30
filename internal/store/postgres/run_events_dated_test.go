package postgres_test

import (
	"slices"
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
			('1', 'a', 'early', 'n', 'j', 'START', '2026-01-02T09:00:00Z', '2026-01-01T10:00:01Z'),
			('2', 'a', 'early', 'n', 'j', 'RUNNING', '2026-01-02T09:00:20Z', '2026-01-01T10:00:20Z'),
			('3', 'a', 'early', 'n', 'j', 'RUNNING', '2026-01-02T09:00:40Z', '2026-01-01T10:00:40Z'),
			('4', 'a', 'early', 'n', 'j', 'COMPLETE', '2026-01-02T09:01:00Z', '2026-01-01T10:01:00Z'),
			('5', 'a', 'edge', 'n', 'j', 'START', '2026-01-01T10:04:59Z', '2026-01-01T10:00:00Z'),
			('6', 'a', 'edge', 'n', 'j', 'COMPLETE', '2026-01-01T10:05:09Z', '2026-01-01T10:00:08Z'),
			('7', 'a', 'real', 'n', 'j', 'FAIL', '2026-01-02Z', '2026-01-02Z'),
			('8', 'a', 'close', 'n', 'j', 'COMPLETE', '2026-01-01T00:04:00Z', '2026-01-01Z'),
			('9', 'a', 'old', 'n', 'j', 'COMPLETE', '2020-01-01Z', '2026-01-01Z'),
			('a', 'a', 'steps', 'n', 'j', 'RUNNING', '2026-01-01T10:10:00Z', '2026-01-01T10:00:00Z'),
			('b', 'a', 'steps', 'n', 'j', 'RUNNING', '2026-01-01T10:20:00Z', '2026-01-01T10:10:00Z'),
			('c', 'a', 'steps', 'n', 'j', 'RUNNING', '2026-01-01T10:30:00Z', '2026-01-01T10:20:00Z')`)
	all := `SELECT id || to_char(event_time AT TIME ZONE 'UTC', ' YYYY-MM-DD HH24:MI:SS') FROM run_history ORDER BY id`
	before := lines(t, pool, all)
	step := migrateTo(t, pool, number)[number-1]
	want := []string{
		"1 2026-01-01 10:00:00", "2 2026-01-01 10:00:20", "3 2026-01-01 10:00:40", "4 2026-01-01 10:01:00",
		"5 2026-01-01 09:59:58", "6 2026-01-01 10:00:08", "7 2026-01-02 00:00:00", "8 2026-01-01 00:04:00", "9 2020-01-01 00:00:00",
		// Each of these takes the time the one before it had.
		"a 2026-01-01 10:00:00", "b 2026-01-01 10:10:00", "c 2026-01-01 10:20:00",
	}
	assert.Equal(t, want, lines(t, pool, all))
	sent := `SELECT id || to_char(sent_time AT TIME ZONE 'UTC', ' YYYY-MM-DD HH24:MI:SS') FROM run_history WHERE sent_time IS NOT NULL ORDER BY id`
	assert.Equal(t, slices.Concat(before[:6], before[9:]), lines(t, pool, sent))
	exec(t, pool, step.UpSQL)
	assert.Equal(t, want, lines(t, pool, all), "running it again changes nothing")
	exec(t, pool, step.DownSQL)
	assert.Equal(t, before, lines(t, pool, all))
	exec(t, pool, step.UpSQL)
	assert.Equal(t, want, lines(t, pool, all))
}

// A date can be anything Postgres keeps, and none may stop the server from starting. Only an event less than a day ahead moves its run: one further ahead counts from when it came in and leaves the others where they are.
func TestRunEventsDated_AnyStoredRow(t *testing.T) {
	number := numberOf(t, "run_events_dated")
	pool := pgtest.EmptyDB(t)
	migrateTo(t, pool, number-1)
	exec(t, pool, `
		ALTER TABLE run_history ALTER COLUMN event_time DROP NOT NULL, ALTER COLUMN created_at DROP NOT NULL;
		INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ('a', 'nightly', 'mrn://asset/job/openlineage/nightly', 'Job', '{OpenLineage}', 'x');
		INSERT INTO run_history (id, asset_id, run_id, job_namespace, job_name, event_type, event_time, created_at) VALUES
			('01', 'a', 'far', 'n', 'j', 'START', '2026-01-01T10:00:00Z', '2026-01-01T10:00:00Z'),
			('02', 'a', 'far', 'n', 'j', 'COMPLETE', '9999-12-31T00:00:00Z', '2026-01-01T10:00:10Z'),
			('03', 'a', 'mixed', 'n', 'j', 'START', '0001-01-01T00:00:00Z', '2026-01-01T10:00:00Z'),
			('04', 'a', 'mixed', 'n', 'j', 'RUNNING', 'infinity', '2026-01-01T10:00:00Z'),
			('05', 'a', 'mixed', 'n', 'j', 'RUNNING', '-infinity', '2026-01-01T10:00:00Z'),
			('06', 'a', 'mixed', 'n', 'j', 'RUNNING', '9999-12-31T00:00:00Z', '2026-01-01T10:00:00Z'),
			('07', 'a', 'mixed', 'n', 'j', 'RUNNING', '294276-12-31T23:59:59Z', '2026-01-01T10:00:00Z'),
			('08', 'a', 'mixed', 'n', 'j', 'RUNNING', '4713-01-01T00:00:00Z BC', '2026-01-01T10:00:00Z'),
			('09', 'a', 'mixed', 'n', 'j', 'RUNNING', NULL, '2026-01-01T10:00:00Z'),
			('10', 'a', 'mixed', 'n', 'j', 'RUNNING', '2026-01-01T10:00:00Z', '2026-01-01T10:00:00Z'),
			('11', 'a', 'mixed', 'n', 'j', 'COMPLETE', '2026-01-01T11:00:00Z', '2026-01-01T10:00:00Z'),
			('12', 'a', 'odd', 'n', 'j', 'START', '9999-12-31T00:00:00Z', 'infinity'),
			('13', 'a', 'odd', 'n', 'j', 'RUNNING', '9999-12-31T00:00:00Z', '-infinity'),
			('14', 'a', 'odd', 'n', 'j', 'COMPLETE', '9999-12-31T00:00:00Z', NULL),
			('15', 'a', 'odd', 'n', 'j', 'FAIL', 'infinity', 'infinity'),
			('16', 'a', 'odd', 'n', 'j', 'ABORT', '294276-12-31T23:59:59Z', '294276-12-31T23:59:59Z'),
			('17', 'a', 'day', 'n', 'j', 'START', '2026-01-02T09:59:59Z', '2026-01-01T10:00:00Z'),
			('18', 'a', 'day', 'n', 'j', 'COMPLETE', '2026-01-02T10:00:20Z', '2026-01-01T10:00:20Z')`)
	all := `SELECT id || COALESCE(to_char(event_time AT TIME ZONE 'UTC', ' YYYY-MM-DD HH24:MI:SS.US'), ' none') FROM run_history ORDER BY id`
	before := lines(t, pool, all)
	step := migrateTo(t, pool, number)[number-1]
	want := slices.Clone(before)
	for i, now := range map[int]string{
		2: "02 2026-01-01 10:00:10.000000",
		// The mixed run is an hour ahead by its last event. What is before the year 1 has nowhere to go.
		4: "04 2026-01-01 10:00:00.000000", 6: "06 2026-01-01 10:00:00.000001", 7: "07 2026-01-01 10:00:00.000002",
		10: "10 2026-01-01 09:00:00.000000", 11: "11 2026-01-01 10:00:00.000000",
		17: "17 2026-01-01 10:00:00.000000", 18: "18 2026-01-01 10:00:20.000000",
	} {
		want[i-1] = now
	}
	got := lines(t, pool, all)
	// Those re-dated to one moment stand in any order.
	assert.ElementsMatch(t, []string{got[3][3:], got[5][3:], got[6][3:]}, []string{want[3][3:], want[5][3:], want[6][3:]})
	got[3], got[5], got[6] = want[3], want[5], want[6]
	assert.Equal(t, want, got)
	kept := lines(t, pool, all)
	exec(t, pool, step.UpSQL)
	assert.Equal(t, kept, lines(t, pool, all), "running it again changes nothing")
	exec(t, pool, step.DownSQL)
	assert.Equal(t, before, lines(t, pool, all))
}
