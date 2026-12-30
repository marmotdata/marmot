package lineage_test

import (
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
