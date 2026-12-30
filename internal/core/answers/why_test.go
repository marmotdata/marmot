package answers

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/sight"
)

var monday = time.Date(2026, 3, 2, 6, 0, 0, 0, time.UTC)

// ran adds an event of a run of a thing, some hours after monday.
func (w world) ran(id, event string, hours int, facets string) {
	w.t.Helper()
	w.exec(`INSERT INTO run_history (id, asset_id, run_id, job_namespace, job_name, event_type, event_time, run_facets) VALUES (gen_random_uuid()::text, $1::text, 'r' || $3::text, 'n', $1::text, $2, $4, $5::jsonb)`,
		id, event, fmt.Sprint(hours), monday.Add(time.Duration(hours)*time.Hour), facets)
}

func runOf(a *Answer, code, id string) *Run {
	for _, l := range a.Lists {
		for _, t := range l.Things {
			if l.Code == code && t.ID == id {
				return t.Run
			}
		}
	}
	return nil
}

// refunds is a table that is filled by way of others, which many read.
func refunds(t *testing.T, sees sight.Sight) world {
	w := newWorld(t, sees)
	w.things("Table", "refunds", "payments", "raw")
	w.things("Job", "sum-up", "copy")
	w.thing("Pipeline", "nightly", "Airflow")
	w.thing("Task", "fetch", "Airflow")
	w.link("pipeline-nightly", "CONTAINS", "task-fetch")
	w.link("task-fetch", "PRODUCES", "table-raw")
	w.link("table-raw", "FEEDS", "job-copy")
	w.link("job-copy", "PRODUCES", "table-payments")
	w.link("table-payments", "FEEDS", "job-sum-up")
	w.link("job-sum-up", "PRODUCES", "table-refunds")
	for n := range 29 {
		id := w.thing("Dashboard", fmt.Sprintf("board-%d", n))
		w.link("table-refunds", "FEEDS", id)
	}
	return w
}

func TestWhyGoesToWhatWentWrongFirst(t *testing.T) {
	w := refunds(t, nil)
	w.ran("pipeline-nightly", "START", 0, `{}`)
	w.ran("pipeline-nightly", "FAIL", 1, `{"errorMessage": {"message": "disk\nfull"}}`)
	w.ran("job-copy", "COMPLETE", 2, `{}`)
	w.ran("job-sum-up", "COMPLETE", 0, `{}`)
	w.ran("job-sum-up", "FAIL", 3, `{"error_message": "no rows"}`)

	a := w.ask(Why, "refunds")
	assert.Equal(t, SaysWhy, a.Says.Code)
	assert.Equal(t, ListCauses, a.Lists[0].Code, "the cause comes before all else")
	assert.Equal(t, []string{"pipeline-nightly"}, ids(a, ListCauses))
	run := runOf(a, ListCauses, "pipeline-nightly")
	require.NotNil(t, run)
	assert.Equal(t, RunFailed, run.State)
	assert.Equal(t, "disk full", run.Error)
	assert.WithinDuration(t, monday.Add(time.Hour), *run.At, 0)
	assert.Equal(t, []string{"job-sum-up"}, ids(a, ListFailedAfter))
	assert.Equal(t, "no rows", runOf(a, ListFailedAfter, "job-sum-up").Error)
	assert.Equal(t, []string{"task-fetch", "table-raw", "job-copy", "table-payments", "job-sum-up"}, ids(a, ListWay))
	assert.Len(t, ids(a, ListNeededBy), 29)
	assert.Equal(t, ListNeededBy, a.Lists[len(a.Lists)-1].Code, "who reads it comes last")
	assert.Equal(t, []string{"pipeline-nightly", "task-fetch"}, a.IDs[:2])
	assert.Len(t, a.IDs, 7+29)

	// A run that went well makes good what failed before
	w.ran("pipeline-nightly", "COMPLETE", 5, `{}`)
	a = w.ask(Why, "refunds")
	assert.Equal(t, []string{"job-sum-up"}, ids(a, ListCauses))
	w.ran("job-sum-up", "START", 6, `{}`)
	a = w.ask(Why, "refunds")
	assert.Equal(t, SaysNoCause, a.Says.Code, "it runs again")
	assert.Equal(t, []string{"job-sum-up"}, ids(a, ListGoing))
	assert.Empty(t, ids(a, ListCauses))
}

// Nothing known to be wrong is said as that, and those who read the thing are not put in its place.
func TestWhyWithNothingKnownToBeWrong(t *testing.T) {
	w := refunds(t, nil)
	a := w.ask(Why, "refunds")
	assert.Equal(t, SaysNoCause, a.Says.Code)
	assert.Zero(t, a.Says.Counts[ListCauses].N)
	assert.Contains(t, a.NotLooked, NotLooked{Code: NotRuns}, "no source here sends any")
	assert.Equal(t, "table-refunds", a.IDs[0])

	w.ran("pipeline-nightly", "COMPLETE", 1, `{}`)
	a = w.ask(Why, "refunds")
	assert.Equal(t, SaysNoCause, a.Says.Code)
	assert.Contains(t, a.NotLooked, NotLooked{Code: NotRuns, Source: "Test"})
	assert.NotContains(t, a.NotLooked, NotLooked{Code: NotRuns})
	assert.NotContains(t, a.NotLooked, NotLooked{Code: NotRuns, Source: "Airflow"})

	// What fails beside it or after it is no reason
	w.ran("dashboard-board-1", "FAIL", 2, `{}`)
	w.thing("Task", "other", "Airflow")
	w.link("pipeline-nightly", "CONTAINS", "task-other")
	w.ran("task-other", "FAIL", 2, `{}`)
	assert.Equal(t, SaysNoCause, w.ask(Why, "refunds").Says.Code)
}

func TestWhyReadsWhatOnlyTheLastRunLeft(t *testing.T) {
	w := refunds(t, nil)
	w.exec(`UPDATE assets SET metadata = '{"last_run_status": "error", "last_run_message": "relation is missing", "last_run_at": "2026-03-02T06:00:00Z"}' WHERE id = 'job-copy'`)
	w.exec(`UPDATE assets SET metadata = '{"last_run_state": "success"}' WHERE id = 'job-sum-up'`)
	a := w.ask(Why, "refunds")
	assert.Equal(t, []string{"job-copy"}, ids(a, ListCauses))
	run := runOf(a, ListCauses, "job-copy")
	require.NotNil(t, run)
	assert.Equal(t, "relation is missing", run.Error)
	require.NotNil(t, run.At)
	assert.WithinDuration(t, monday, *run.At, 0)
}

// A thing somebody may not see is neither named as the cause nor hinted at.
func TestWhyTellsNothingOfWhatIsHidden(t *testing.T) {
	hidden := closed{"job-copy": true}
	w := refunds(t, hidden)
	before := tell(t, w, Why, "refunds")
	w.ran("job-copy", "FAIL", 1, `{"error_message": "secret words"}`)
	w.ran("pipeline-nightly", "FAIL", 1, `{}`)
	after := tell(t, w, Why, "refunds")
	assert.Equal(t, before, after)
	assert.False(t, strings.Contains(after, "job-copy"))
}
