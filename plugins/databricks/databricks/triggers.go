package databricks

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// Triggers watch the workspace and report what goes wrong as typed events. They only ever read. Which triggers run, and every parameter they take, comes from the runner's own local policy: Marmot never sends a trigger or its parameters to the plugin, it only receives the events.

const triggerJobRunFailed = "job_run_failed"

// maxRunWindow is how far back a watch looks for runs that started before it polled.
const maxRunWindow = 48 * time.Hour

const (
	defaultPollSeconds = 60
	minPollSeconds     = 30
	maxPollSeconds     = 3600
)

// runConditions maps each result a failed run can end with to the condition its event reports.
var runConditions = map[string]string{
	"FAILED":                          "failed",
	"TIMEDOUT":                        "timed_out",
	"INTERNAL_ERROR":                  "internal_error",
	"MAXIMUM_CONCURRENT_RUNS_REACHED": "maximum_concurrent_runs_reached",
	"UPSTREAM_FAILED":                 "upstream_failed",
}

func runConditionNames() []string {
	names := make([]string, 0, len(runConditions))
	for _, c := range runConditions {
		names = append(names, c)
	}
	slices.Sort(names)
	return names
}

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name:        triggerJobRunFailed,
		Version:     1,
		Title:       "Job run failed",
		Description: "Fires once for each job run that finishes failed, timed out, with an internal error, skipped at its concurrency limit or after an upstream task failed. It polls the runs that completed since the watch started.",
		Targets:     []pluginsdk.TargetKind{kindJobRun},
		Conditions:  runConditionNames(),
		Params: []pluginsdk.ToolParam{
			{Name: "job_ids", Description: "Jobs to watch. Empty watches every job the principal can see", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 16, Pattern: `[0-9]+`},
			{Name: "poll_seconds", Description: "Seconds between polls, from 30 to 3600. Defaults to 60", Type: pluginsdk.ParamInt, Min: minPollSeconds, Max: maxPollSeconds},
		},
	}}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch polls for job runs that failed since it started, until ctx ends. A bad config or a failed first poll fails here, before any event, so a runner learns of it when it starts.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerJobRunFailed {
		return fmt.Errorf("trigger %q is not in the plugin's manifest", trigger)
	}
	config, err := parseConfig(rawConfig)
	if err != nil {
		return err
	}
	c, err := s.newClient(ctx, config, rawConfig, "")
	if err != nil {
		return err
	}
	w := &runWatch{client: c, emit: emit, seen: map[int64]int64{}, now: time.Now}
	if ids, ok := params["job_ids"].([]string); ok {
		for _, id := range ids {
			n, err := strconv.ParseInt(id, 10, 64)
			if err != nil {
				return fmt.Errorf("job_ids: %q is not a job ID", id)
			}
			w.jobIDs = append(w.jobIDs, n)
		}
	}
	interval := time.Duration(defaultPollSeconds) * time.Second
	if n, ok := params["poll_seconds"].(int64); ok {
		interval = time.Duration(n) * time.Second
	}
	return w.run(ctx, interval)
}

// runWatch is one job_run_failed watch.
type runWatch struct {
	client *client
	emit   func(pluginsdk.TriggerEvent) error
	jobIDs []int64
	// since is the earliest start time, in epoch milliseconds, a run must have to be reported, so the watch reports what fails from when it starts rather than the workspace's history.
	since int64
	// seen maps each run already reported to its start time, so a run is reported once and the map forgets runs older than the window.
	seen map[int64]int64
	now  func() time.Time
}

func (w *runWatch) run(ctx context.Context, interval time.Duration) error {
	w.since = w.now().Add(-interval).UnixMilli()
	if err := w.poll(ctx); err != nil {
		return err
	}
	for {
		if err := w.client.sleep(ctx, interval); err != nil {
			return nil
		}
		if err := w.poll(ctx); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
	}
}

// poll reads the runs that completed since the watch started and emits one event for each new failure.
func (w *runWatch) poll(ctx context.Context) error {
	// A watch that runs for weeks would read ever more runs each poll, so the window trails by maxRunWindow; a run that takes longer than that to fail is not reported.
	if floor := w.now().Add(-maxRunWindow).UnixMilli(); floor > w.since {
		w.since = floor
		for id, start := range w.seen {
			if start < floor {
				delete(w.seen, id)
			}
		}
	}
	jobs := w.jobIDs
	if len(jobs) == 0 {
		jobs = []int64{0}
	}
	for _, jobID := range jobs {
		q := url.Values{"completed_only": {"true"}, "start_time_from": {strconv.FormatInt(w.since, 10)}}
		if jobID > 0 {
			q.Set("job_id", strconv.FormatInt(jobID, 10))
		}
		runs, err := list[jobRun](ctx, w.client, pager{path: "/api/2.2/jobs/runs/list", itemsKey: "runs", sizeKey: "limit", tokenKey: "page_token", query: q, stopOnHasMore: true, maxSize: 25})
		if err != nil {
			return fmt.Errorf("listing completed job runs: %w", err)
		}
		for _, r := range runs {
			condition, failed := runConditions[r.State.ResultState]
			if _, done := w.seen[r.RunID]; !failed || done {
				continue
			}
			w.seen[r.RunID] = r.StartTime
			observed := w.now().UTC()
			if r.EndTime > 0 {
				observed = time.UnixMilli(r.EndTime).UTC()
			}
			runID, job := strconv.FormatInt(r.RunID, 10), strconv.FormatInt(r.JobID, 10)
			err := w.emit(pluginsdk.TriggerEvent{
				Target: pluginsdk.TriggerTarget{Kind: kindJobRun, Namespace: job, Name: runID},
				Facts: map[string]any{
					"condition": condition, "job_id": job, "run_id": runID,
					"result_state": r.State.ResultState, "attempt_number": int64(r.AttemptNumber),
				},
				ObservedAt:  observed,
				Fingerprint: pluginsdk.TriggerFingerprint(triggerJobRunFailed, condition, job, runID),
				Detail:      r.State.StateMessage,
			})
			if err != nil {
				return err
			}
		}
	}
	return nil
}
