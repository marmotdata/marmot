package bigquery

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// listedJob is one entry of a jobs.list answer with projection=full: a finished query job writing marts.<table>, failed when reason is set.
func listedJob(id, table, reason string, ended time.Time, labels string) string {
	status := `{"state":"DONE"}`
	if reason != "" {
		status = fmt.Sprintf(`{"state":"DONE","errorResult":{"reason":%q,"message":"Syntax error: Unexpected end of script"}}`, reason)
	}
	return fmt.Sprintf(`{"id":"p:US.%[1]s","jobReference":{"projectId":"p","jobId":%[1]q,"location":"US"},"state":"DONE","status":%[2]s,
 "statistics":{"creationTime":"%[3]d","endTime":"%[4]d","query":{"statementType":"INSERT"}},
 "configuration":{"query":{"query":"INSERT ...","destinationTable":{"projectId":"p","datasetId":"marts","tableId":%[5]q}},"labels":{%[6]s}},"user_email":"ada@example.com"}`,
		id, status, ended.Add(-time.Minute).UnixMilli(), ended.UnixMilli(), table, labels)
}

// job_failed reports each failed job on a watched dataset once, scheduled queries marked as such, and passes over successes, jobs elsewhere and jobs that ended before the watch began.
func TestJobFailedWatch(t *testing.T) {
	f := newFakeBigQuery(t)
	started := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	later := started.Add(5 * time.Minute)
	jobs := []string{
		listedJob("failed_1", "daily", "invalidQuery", later, `"data_source_id":"scheduled_query"`),
		listedJob("ok_1", "daily", "", later, ""),
		listedJob("before_start", "daily", "invalidQuery", started.Add(-time.Minute), ""),
	}
	// A failure on an unwatched dataset.
	other := listedJob("elsewhere", "daily", "invalidQuery", later, "")
	other = strings.Replace(other, `"datasetId":"marts"`, `"datasetId":"scratch"`, 1)
	jobs = append(jobs, other)
	body := `{"kind":"bigquery#jobList","jobs":[` + jobs[0] + "," + jobs[1] + "," + jobs[2] + "," + jobs[3] + `]}`
	f.on(http.MethodGet, "/projects/p/jobs", http.StatusOK, body)

	config := &Config{ProjectID: "p", UseDefaultCredentials: true}
	config.ApplyDefaults(pluginsdk.RawConfig{})
	client, err := newClient(t.Context(), config, bigqueryReadOnlyScope)
	require.NoError(t, err)
	defer client.Close()

	var events []pluginsdk.TriggerEvent
	spec := TriggerSpecs()[0]
	w := &jobWatch{
		project: "p", datasets: []string{"marts"}, list: clientJobLister(client), seen: map[string]time.Time{},
		now:     func() time.Time { return later },
		started: started,
		emit: func(ev pluginsdk.TriggerEvent) error {
			ev.Trigger = triggerJobFailed
			_, err := pluginsdk.CheckTriggerEvent(spec, ev)
			require.NoError(t, err)
			events = append(events, ev)
			return nil
		},
	}
	require.NoError(t, w.poll(t.Context()))
	require.NoError(t, w.poll(t.Context()))

	require.Len(t, events, 1, "one failure on marts after the start, reported once")
	ev := events[0]
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: targetJob, Namespace: "p", Name: "US.failed_1"}, ev.Target)
	assert.Equal(t, map[string]any{
		"condition": "failed", "job_id": "failed_1", "location": "US", "job_type": "QUERY",
		"dataset": "marts", "table": "daily", "scheduled": true, "reason": "invalidQuery", "statement_type": "INSERT",
	}, ev.Facts)
	assert.Equal(t, "Syntax error: Unexpected end of script", ev.Detail)
	assert.Equal(t, later, ev.ObservedAt)

	list := f.calls(http.MethodGet, "/projects/p/jobs")
	require.NotEmpty(t, list)
	q := list[0].query
	assert.Contains(t, q, "allUsers=true")
	assert.Contains(t, q, "stateFilter=done")
	assert.Contains(t, q, "projection=full")
	assert.Contains(t, q, fmt.Sprintf("minCreationTime=%d", later.Add(-jobWindow).UnixMilli()))
}

func TestWatchRefusesAnUnknownTriggerOrNoDatasets(t *testing.T) {
	config := pluginsdk.RawConfig{"project_id": "p", "use_default_credentials": true}
	require.Error(t, (&Source{}).Watch(t.Context(), config, "nope", nil, nil))
	require.Error(t, (&Source{}).Watch(t.Context(), config, triggerJobFailed, map[string]any{}, nil))
}
