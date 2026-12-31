//go:build e2e

package harness

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// JobRun is the part of an ingestion job run the tests read.
type JobRun struct {
	ID                 string  `json:"id"`
	ScheduleID         *string `json:"schedule_id"`
	PluginRunID        *string `json:"plugin_run_id"`
	Status             string  `json:"status"`
	ErrorMessage       *string `json:"error_message"`
	Log                *string `json:"log"`
	AssetsCreated      int     `json:"assets_created"`
	AssetsUpdated      int     `json:"assets_updated"`
	AssetsDeleted      int     `json:"assets_deleted"`
	LineageCreated     int     `json:"lineage_created"`
	DocumentationAdded int     `json:"documentation_added"`
	// Warnings are what a run that went through could not read or had to work around.
	Warnings []string `json:"warnings"`
}

// Done reports whether the run has stopped.
func (r *JobRun) Done() bool {
	switch r.Status {
	case "succeeded", "failed", "cancelled":
		return true
	}
	return false
}

// Pipeline is an ingestion schedule created for a test.
type Pipeline struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// config is what CreatePipeline sent, kept so RepointPipeline can send the real secrets the API returns masked, as Marmot only keeps a stored secret while the connection settings are unchanged
	config map[string]any
}

// CreatePipeline creates a disabled pipeline (a schedule with no cron) for pluginID and deletes it when the test ends unless keep is set in the environment.
func (c *Client) CreatePipeline(t testing.TB, name, pluginID string, config map[string]any) *Pipeline {
	t.Helper()
	var p Pipeline
	c.JSON(t, http.MethodPost, "/api/v1/ingestion/schedules", map[string]any{
		"name":            name,
		"plugin_id":       pluginID,
		"config":          config,
		"cron_expression": "",
		"enabled":         false,
	}, http.StatusCreated, &p)
	if p.ID == "" {
		t.Fatalf("creating pipeline %s returned no id", name)
	}
	p.config = deepCopy(config)
	return &p
}

// DeletePipeline removes a pipeline.
func (c *Client) DeletePipeline(t testing.TB, id string) {
	t.Helper()
	r := c.Do(t, http.MethodDelete, "/api/v1/ingestion/schedules/"+id, nil)
	if r.Status != http.StatusNoContent && r.Status != http.StatusOK && r.Status != http.StatusNotFound {
		t.Errorf("deleting pipeline %s: status %d: %s", id, r.Status, truncate(r.Body))
	}
}

// RunPipeline triggers a run of the pipeline and waits for it to stop. It does not judge the outcome; callers assert on Status.
func (c *Client) RunPipeline(t testing.TB, pipelineID string, timeout time.Duration) *JobRun {
	t.Helper()
	var run JobRun
	c.JSON(t, http.MethodPost, "/api/v1/ingestion/schedules/"+pipelineID+"/trigger", nil, http.StatusCreated, &run)
	return c.WaitRun(t, run.ID, timeout)
}

// WaitRun polls a job run until it stops or the deadline passes. Polling here waits for an asynchronous job; it never retries an assertion.
func (c *Client) WaitRun(t testing.TB, runID string, timeout time.Duration) *JobRun {
	t.Helper()
	run, done := c.pollRun(t, runID, timeout)
	if !done {
		t.Fatalf("job run %s still %s after %s", runID, run.Status, timeout)
	}
	return run
}

// pollRun polls a job run until it stops, reporting false with the run as last seen when the deadline passes first.
func (c *Client) pollRun(t testing.TB, runID string, timeout time.Duration) (*JobRun, bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		var run JobRun
		c.JSON(t, http.MethodGet, "/api/v1/ingestion/runs/"+runID, nil, http.StatusOK, &run)
		if run.Done() {
			return &run, true
		}
		if time.Now().After(deadline) {
			return &run, false
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// RequireSucceeded fails the test with the run's error and log when it did not succeed.
func RequireSucceeded(t testing.TB, run *JobRun) {
	t.Helper()
	if run.Status == "succeeded" {
		return
	}
	msg, logText := "", ""
	if run.ErrorMessage != nil {
		msg = *run.ErrorMessage
	}
	if run.Log != nil {
		logText = *run.Log
		if len(logText) > 4000 {
			logText = logText[len(logText)-4000:]
		}
	}
	t.Fatalf("job run %s ended %s: %s\n%s", run.ID, run.Status, msg, logText)
}

// AssertEmptiedKept fails the test unless a run that found a container empty kept the last asset it had held and said so in one warning, as Marmot does when the plugin cannot say what it could not read.
func AssertEmptiedKept(t testing.TB, run *JobRun) {
	t.Helper()
	if run.AssetsDeleted != 0 {
		t.Errorf("run that found a container empty deleted %d assets, want 0", run.AssetsDeleted)
	}
	var said []string
	for _, w := range run.Warnings {
		if strings.HasPrefix(w, "This run found nothing in ") {
			said = append(said, w)
		}
	}
	if len(said) != 1 || !strings.Contains(said[0], "Marmot kept the 1 asset it knew from there") {
		t.Errorf("run that found a container empty must say once that it kept its 1 asset, its warnings are %q", run.Warnings)
	}
}

// RunEntity is one entity a run touched.
type RunEntity struct {
	EntityType string `json:"entity_type"`
	EntityMRN  string `json:"entity_mrn"`
	EntityName string `json:"entity_name"`
	Status     string `json:"status"`
}

// RunEntities lists every entity a job run recorded.
func (c *Client) RunEntities(t testing.TB, runID string) []RunEntity {
	t.Helper()
	var all []RunEntity
	for offset := 0; ; offset += 1000 {
		var page struct {
			Entities []RunEntity `json:"entities"`
			Total    int         `json:"total"`
		}
		c.JSON(t, http.MethodGet, fmt.Sprintf("/api/v1/ingestion/runs/%s/entities?limit=1000&offset=%d", runID, offset), nil, http.StatusOK, &page)
		all = append(all, page.Entities...)
		if len(page.Entities) < 1000 || len(all) >= page.Total {
			return all
		}
	}
}
