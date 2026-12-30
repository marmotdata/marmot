package databricks

import (
	"context"
	"net/url"
	"strconv"

	"github.com/rs/zerolog/log"
)

// maxErrorRuns is how many of a job's newest failed runs are asked for their error, as each needs two requests of its own.
const maxErrorRuns = 3

// readRunErrors reads the error of a job's newest failed runs from the output of the task that failed, as the list of runs has only a state message that often says no more than that a task failed.
func (d *discovery) readRunErrors(ctx context.Context, runs []jobRun) {
	asked := 0
	for i := range runs {
		r := &runs[i]
		if r.active() || r.EndTime <= 0 || runEventType(r.State.ResultState) != "FAIL" {
			continue
		}
		if asked++; asked > maxErrorRuns {
			return
		}
		message, err := d.client.runFailure(ctx, r.RunID)
		if err != nil {
			log.Debug().Err(err).Int64("job_id", r.JobID).Int64("run_id", r.RunID).Msg("Failed to read why a run failed")
			continue
		}
		r.failure = message
	}
}

// firstFailed is the run ID of the first task that failed for good, or 0. A task that was tried again counts by its last try, and one that only waited for a failed one doesn't.
func firstFailed(tasks []runTask) int64 {
	last := map[string]runTask{}
	for _, t := range tasks {
		if before, ok := last[t.TaskKey]; !ok || t.StartTime >= before.StartTime {
			last[t.TaskKey] = t
		}
	}
	var first runTask
	for _, t := range last {
		if t.RunID == 0 || t.State.ResultState == "UPSTREAM_FAILED" || t.State.ResultState == "" || runEventType(t.State.ResultState) != "FAIL" {
			continue
		}
		if first.RunID == 0 || t.EndTime < first.EndTime || t.EndTime == first.EndTime && t.RunID < first.RunID {
			first = t
		}
	}
	return first.RunID
}

// runFailure is the error of the first task that failed in a run, or "" when none has one.
func (c *client) runFailure(ctx context.Context, runID int64) (string, error) {
	var r jobRun
	if err := c.get(ctx, "/api/2.2/jobs/runs/get", url.Values{"run_id": {strconv.FormatInt(runID, 10)}}, &r); err != nil {
		return "", err
	}
	task := firstFailed(r.Tasks)
	if task == 0 {
		return "", nil
	}
	var out struct {
		Error string `json:"error"`
	}
	if err := c.get(ctx, "/api/2.2/jobs/runs/get-output", url.Values{"run_id": {strconv.FormatInt(task, 10)}}, &out); err != nil {
		return "", err
	}
	return out.Error, nil
}
