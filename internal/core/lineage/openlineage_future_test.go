package lineage_test

import (
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/plugin"
)

func (h *olHarness) lastStatus(job string) string {
	h.t.Helper()
	got, err := h.lineage.GetAssetLineage(h.ctx, h.asset(job).ID, 1, "both")
	require.NoError(h.t, err)
	for _, n := range got.Nodes {
		if n.Asset != nil && n.Asset.MRN != nil && *n.Asset.MRN == job {
			return n.LastRunStatus
		}
	}
	return ""
}

// An event dated ahead of the server's clock counts from when it came in, so the runs after it still say how the job stands.
func TestAnEventDatedAheadCountsAsReceivedNow(t *testing.T) {
	h := newHarness(t)
	before := time.Now()
	ahead := timedEvent("COMPLETE", "early", "2099-01-01T00:00:00Z", nil)
	h.sendJSON(ahead)
	job := jobMRN("nightly")
	first := h.runsOf(job)
	require.Len(t, first, 1)
	assert.WithinRange(t, first[0].EventTime, before.Add(-time.Second), time.Now().Add(time.Second))
	for _, s := range h.asset(job).Sources {
		assert.False(t, s.LastSyncAt.After(time.Now()), "%s", s.Name)
		assert.NotContains(t, s.Properties["event_time"], "2099")
	}

	h.sendJSON(timedEvent("FAIL", "real", time.Now().UTC().Format(time.RFC3339Nano), nil))
	h.sendJSON(ahead)
	list := h.runsOf(job)
	require.Len(t, list, 2)
	assert.Equal(t, "real", list[0].RunID, "sending the early one again changes nothing")
	assert.True(t, first[0].EventTime.Equal(list[1].EventTime))
	assert.Equal(t, "failed", h.lastStatus(job))
}

// Clocks differ a little, and a run's own times stay as they were sent.
func TestAnEventALittleAheadKeepsItsTime(t *testing.T) {
	h := newHarness(t)
	when := time.Now().Add(2 * time.Minute).UTC().Truncate(time.Second)
	h.sendJSON(timedEvent("COMPLETE", "r", when.Format(time.RFC3339), nil))
	assert.True(t, when.Equal(h.runsOf(jobMRN("nightly"))[0].EventTime))
}

// The run history a plugin sends follows the same rule.
func TestRunHistoryDatedAheadCountsAsReceivedNow(t *testing.T) {
	h := newHarness(t)
	job := jobMRN("nightly")
	h.sendJSON(timedEvent("START", "s", "2026-01-01T00:00:00Z", nil))
	run, err := h.runs.StartRunAs(h.ctx, "airflow", "airflow", "tester", "user:tester", plugin.RawPluginConfig{})
	require.NoError(t, err)
	ahead := runs.RunHistoryInput{AssetMRN: job, RunID: "early", JobName: "nightly", EventType: "COMPLETE", EventTime: time.Now().AddDate(10, 0, 0)}
	for range 2 {
		_, err := h.runs.ProcessRunHistory(h.ctx, run.RunID, []runs.RunHistoryInput{ahead})
		require.NoError(t, err)
	}
	real := runs.RunHistoryInput{AssetMRN: job, RunID: "real", JobName: "nightly", EventType: "FAIL", EventTime: time.Now()}
	_, err = h.runs.ProcessRunHistory(h.ctx, run.RunID, []runs.RunHistoryInput{real, ahead})
	require.NoError(t, err)
	assert.Equal(t, "real", h.runsOf(job)[0].RunID)
	assert.Equal(t, "failed", h.lastStatus(job))
}

// ahead is a time of a clock that is some way ahead of the server's.
func ahead(by time.Duration) string {
	return time.Now().Add(by).UTC().Format(time.RFC3339Nano)
}

// An event is known by the date it was sent with, also once that date is no longer ahead.
func TestAnEventSentAgainAfterItsDateIsStoredOnce(t *testing.T) {
	h := newHarness(t)
	early := timedEvent("COMPLETE", "r", ahead(5*time.Minute+1500*time.Millisecond), nil)
	h.sendJSON(early)
	first := h.runsOf(jobMRN("nightly"))[0].EventTime
	time.Sleep(2 * time.Second)
	h.sendJSON(early)
	assert.EqualValues(t, 1, h.query(`SELECT count(*) AS n FROM run_history`)[0]["n"])
	assert.True(t, first.Equal(h.runsOf(jobMRN("nightly"))[0].EventTime))
}

// All events of a run move by the same amount, so a run of ten seconds stays one, however far its clock is ahead and in whichever order its events come in.
func TestARunDatedAheadKeepsItsDuration(t *testing.T) {
	for name, by := range map[string]time.Duration{"an hour": time.Hour, "almost five minutes": 299 * time.Second, "almost a day": 24*time.Hour - time.Minute} {
		for _, backwards := range []bool{false, true} {
			t.Run(name, func(t *testing.T) {
				h := newHarness(t)
				begin := time.Now().UTC().Truncate(time.Microsecond).Add(by)
				events := []map[string]any{}
				for i, kind := range []string{"START", "RUNNING", "RUNNING", "COMPLETE"} {
					events = append(events, timedEvent(kind, "r", begin.Add(time.Duration(i)*10*time.Second/3).Truncate(time.Microsecond).Format(time.RFC3339Nano), nil))
				}
				if backwards {
					slices.Reverse(events)
				}
				for range 2 {
					for _, e := range events {
						h.sendJSON(e)
					}
				}
				assert.EqualValues(t, 4, h.query(`SELECT count(*) AS n FROM run_history`)[0]["n"])
				run := h.runsOf(jobMRN("nightly"))[0]
				require.NotNil(t, run.DurationMs)
				assert.EqualValues(t, 10000, *run.DurationMs)
				assert.Equal(t, "COMPLETE", run.Status)
				assert.WithinRange(t, *run.EndTime, time.Now().Add(-time.Minute), time.Now().Add(5*time.Minute))
			})
		}
	}
}

// A plugin sends a whole run at once, which may have taken longer than clocks differ.
func TestALongRunDatedAheadKeepsItsDuration(t *testing.T) {
	h := newHarness(t)
	h.sendJSON(timedEvent("START", "s", "2026-01-01T00:00:00Z", nil))
	run, err := h.runs.StartRunAs(h.ctx, "airflow", "airflow", "tester", "user:tester", plugin.RawPluginConfig{})
	require.NoError(t, err)
	begin := time.Now().UTC().Add(20 * time.Hour).Truncate(time.Second)
	event := func(kind string, after time.Duration) runs.RunHistoryInput {
		return runs.RunHistoryInput{AssetMRN: jobMRN("nightly"), RunID: "long", JobName: "nightly", EventType: kind, EventTime: begin.Add(after)}
	}
	_, err = h.runs.ProcessRunHistory(h.ctx, run.RunID, []runs.RunHistoryInput{event("START", 0), event("RUNNING", time.Hour), event("RUNNING", 2*time.Hour), event("COMPLETE", 3*time.Hour)})
	require.NoError(t, err)
	long := h.runsOf(jobMRN("nightly"))[0]
	require.Equal(t, "long", long.RunID)
	require.NotNil(t, long.DurationMs)
	assert.EqualValues(t, 3*60*60*1000, *long.DurationMs)
	assert.WithinRange(t, *long.EndTime, time.Now().Add(-time.Minute), time.Now().Add(time.Second))
}

// Two events of a run that come in together move by one amount.
func TestEventsOfARunAtOnce(t *testing.T) {
	h := newHarness(t)
	h.sendJSON(timedEvent("START", "s", "2026-01-01T00:00:00Z", nil))
	run, err := h.runs.StartRunAs(h.ctx, "airflow", "airflow", "tester", "user:tester", plugin.RawPluginConfig{})
	require.NoError(t, err)
	begin := time.Now().UTC().Add(12 * time.Hour).Truncate(time.Second)
	var all sync.WaitGroup
	for i, kind := range []string{"START", "RUNNING", "OTHER", "COMPLETE"} {
		all.Go(func() {
			_, err := h.runs.ProcessRunHistory(h.ctx, run.RunID, []runs.RunHistoryInput{{AssetMRN: jobMRN("nightly"), RunID: "once", JobName: "nightly", EventType: kind, EventTime: begin.Add(time.Duration(i) * time.Hour)}})
			assert.NoError(t, err)
		})
	}
	all.Wait()
	moved := h.query(`SELECT count(*) AS n, count(DISTINCT sent_time - event_time) AS amounts FROM run_history WHERE run_id = 'once'`)[0]
	assert.EqualValues(t, 4, moved["n"])
	assert.EqualValues(t, 1, moved["amounts"])
}

// A date a day or more ahead says nothing of the clock, so only the event with it counts from when it came in, and the rest of the run stays where it is.
func TestAnEventDatedFarAheadMovesNoOther(t *testing.T) {
	for _, far := range []string{"9999-12-31T23:59:59Z", "5000-01-01T00:00:00Z", ahead(25 * time.Hour)} {
		for _, farFirst := range []bool{false, true} {
			t.Run(far, func(t *testing.T) {
				h := newHarness(t)
				start := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
				events := []map[string]any{timedEvent("START", "r", start.Format(time.RFC3339), nil), timedEvent("COMPLETE", "r", far, nil), timedEvent("RUNNING", "r", far, nil)}
				if farFirst {
					slices.Reverse(events)
				}
				for range 2 {
					for _, e := range events {
						h.sendJSON(e)
					}
				}
				assert.EqualValues(t, 3, h.query(`SELECT count(*) AS n FROM run_history`)[0]["n"])
				run := h.runsOf(jobMRN("nightly"))[0]
				require.NotNil(t, run.StartTime)
				require.NotNil(t, run.EndTime)
				assert.True(t, start.Equal(*run.StartTime), run.StartTime)
				assert.WithinRange(t, *run.EndTime, time.Now().Add(-time.Minute), time.Now().Add(time.Second))
			})
		}
	}
}

// The oldest date there is keeps its place when the run it is in moves, as does a far one stored before.
func TestARunThatMovesLeavesTheOddestDates(t *testing.T) {
	h := newHarness(t)
	h.sendJSON(timedEvent("START", "r", "0001-01-01T00:00:00Z", nil))
	h.exec(`INSERT INTO run_history (id, asset_id, run_id, job_namespace, job_name, event_type, event_time)
		SELECT 'old', asset_id, run_id, job_namespace, job_name, 'OTHER', '9999-12-31Z' FROM run_history`)
	h.sendJSON(timedEvent("RUNNING", "r", ahead(-time.Minute), nil))
	h.sendJSON(timedEvent("COMPLETE", "r", ahead(time.Hour), nil))
	h.sendJSON(timedEvent("RUNNING", "r", "0001-01-01T00:00:00Z", nil))
	run := h.runsOf(jobMRN("nightly"))[0]
	require.NotNil(t, run.StartTime)
	assert.Equal(t, 1, run.StartTime.UTC().Year())
	assert.EqualValues(t, 2, h.query(`SELECT count(*) AS n FROM run_history WHERE sent_time IS NOT NULL`)[0]["n"])
}
