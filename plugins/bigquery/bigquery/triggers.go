package bigquery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"cloud.google.com/go/bigquery"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/api/iterator"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The trigger watches the project's jobs and reports the ones that fail on the datasets it watches, scheduled queries included. It only reads. Which datasets it watches, and every parameter it takes, comes from the runner's own local policy: Marmot never sends a trigger or its parameters to the plugin, it only receives the events.

const triggerJobFailed = "job_failed"

const (
	defaultJobPollSeconds = 60
	minJobPollSeconds     = 30
	maxJobPollSeconds     = 3600
	// jobWindow is how far back a poll looks for jobs created before it, so a long job that fails is still reported; a job that runs longer than this before failing is not.
	jobWindow = 24 * time.Hour
	// maxJobsPerPoll bounds how many finished jobs one poll reads.
	maxJobsPerPoll = 2000
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name:    triggerJobFailed,
		Version: 1,
		Title:   "Job failed",
		Description: "Fires once for each query, load, copy or extract job that finishes with an error and reads or writes a table in a watched dataset, from when the watch starts. Scheduled queries are jobs too, and their events say so. " +
			"Needs bigquery.jobs.listAll on the project to see other users' jobs. The error message travels only as untrusted detail.",
		Targets:    []pluginsdk.TargetKind{targetJob},
		Conditions: []string{"failed"},
		Params: []pluginsdk.ToolParam{
			{Name: "datasets", Description: "Datasets in the pipeline's project to watch", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 1024, Pattern: datasetPattern},
			{Name: "poll_seconds", Description: "Seconds between polls, from 30 to 3600. Defaults to 60", Type: pluginsdk.ParamInt, Min: minJobPollSeconds, Max: maxJobPollSeconds},
		},
	}}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec { return TriggerSpecs() }

// Watch polls for failed jobs on the watched datasets until ctx ends. A bad config or a failed first poll fails here, before any event, so a runner learns of it when it starts.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerJobFailed {
		return status.Errorf(codes.InvalidArgument, "trigger %q is not in the plugin's manifest", trigger)
	}
	cfg, err := parseConfig(rawConfig)
	if err != nil {
		return err
	}
	datasets, _ := params["datasets"].([]string)
	if len(datasets) == 0 {
		return status.Error(codes.InvalidArgument, "datasets names no dataset to watch")
	}
	interval := time.Duration(defaultJobPollSeconds) * time.Second
	if n, ok := params["poll_seconds"].(int64); ok && n > 0 {
		interval = time.Duration(n) * time.Second
	}
	client, err := newClient(ctx, cfg, bigqueryReadOnlyScope)
	if err != nil {
		return fmt.Errorf("connecting to BigQuery: %w", err)
	}
	defer client.Close()
	w := &jobWatch{
		project:  cfg.ProjectID,
		datasets: datasets,
		list:     clientJobLister(client),
		emit:     emit,
		seen:     map[string]time.Time{},
		now:      time.Now,
	}
	if s.now != nil {
		w.now = s.now
	}
	return w.run(ctx, interval)
}

// jobLister lists the project's finished jobs created since a time, every user's included.
type jobLister func(ctx context.Context, since time.Time) ([]*bigquery.Job, error)

func clientJobLister(client *bigquery.Client) jobLister {
	return func(ctx context.Context, since time.Time) ([]*bigquery.Job, error) {
		it := client.Jobs(ctx)
		it.AllUsers = true
		it.State = bigquery.Done
		it.MinCreationTime = since
		var jobs []*bigquery.Job
		for len(jobs) < maxJobsPerPoll {
			job, err := it.Next()
			if errors.Is(err, iterator.Done) {
				break
			}
			if err != nil {
				return nil, err
			}
			jobs = append(jobs, job)
		}
		return jobs, nil
	}
}

// jobWatch is one job_failed watch.
type jobWatch struct {
	project  string
	datasets []string
	list     jobLister
	emit     func(pluginsdk.TriggerEvent) error
	// started is when the watch began: a job that finished before it is not reported, so the watch reports what fails from when it starts rather than the project's history.
	started time.Time
	// seen maps each job already reported or passed over to its creation time, so a job is looked at once and the map forgets jobs older than the window.
	seen map[string]time.Time
	now  func() time.Time
}

func (w *jobWatch) run(ctx context.Context, interval time.Duration) error {
	w.started = w.now()
	if err := w.poll(ctx); err != nil {
		return err
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
		if err := w.poll(ctx); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
	}
}

// poll reads the jobs that finished within the window and emits one event for each new failure on a watched dataset.
func (w *jobWatch) poll(ctx context.Context) error {
	floor := w.now().Add(-jobWindow)
	for id, created := range w.seen {
		if created.Before(floor) {
			delete(w.seen, id)
		}
	}
	jobs, err := w.list(ctx, floor)
	if err != nil {
		return fmt.Errorf("listing finished jobs: %w", err)
	}
	for _, job := range jobs {
		key := job.Location() + "." + job.ID()
		if _, done := w.seen[key]; done {
			continue
		}
		st := job.LastStatus()
		if st == nil || st.State != bigquery.Done {
			continue
		}
		var created, ended time.Time
		if st.Statistics != nil {
			created, ended = st.Statistics.CreationTime, st.Statistics.EndTime
		}
		w.seen[key] = created
		if !ended.IsZero() && ended.Before(w.started) {
			continue
		}
		jobErr := st.Err()
		if jobErr == nil {
			continue
		}
		table, ok := w.watchedTable(job)
		if !ok {
			continue
		}
		var reason, message string
		var bqErr *bigquery.Error
		if errors.As(jobErr, &bqErr) {
			reason, message = bqErr.Reason, bqErr.Message
		} else {
			message = jobErr.Error()
		}
		observed := w.now().UTC()
		if !ended.IsZero() {
			observed = ended.UTC()
		}
		facts := map[string]any{
			"condition": "failed",
			"job_id":    job.ID(),
			"location":  job.Location(),
			"job_type":  jobType(job),
			"dataset":   table.dataset,
			"table":     table.table,
			"scheduled": isScheduledQuery(job),
		}
		if reason != "" {
			facts["reason"] = reason
		}
		if qs, ok := statisticsOf(st).(*bigquery.QueryStatistics); ok && qs.StatementType != "" {
			facts["statement_type"] = qs.StatementType
		}
		err := w.emit(pluginsdk.TriggerEvent{
			Target:      pluginsdk.TriggerTarget{Kind: targetJob, Namespace: w.project, Name: job.Location() + "." + job.ID()},
			Facts:       facts,
			ObservedAt:  observed,
			Fingerprint: pluginsdk.TriggerFingerprint(triggerJobFailed, w.project, job.Location(), job.ID()),
			Detail:      message,
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// watchedTable returns the first table the job reads or writes in a watched dataset of the project.
func (w *jobWatch) watchedTable(job *bigquery.Job) (tableRef, bool) {
	for _, r := range jobTables(job) {
		if r.project == w.project && slices.Contains(w.datasets, r.dataset) {
			return r, true
		}
	}
	return tableRef{}, false
}

// isScheduledQuery reports whether the BigQuery Data Transfer Service started the job for a scheduled query, which labels its jobs with data_source_id scheduled_query.
func isScheduledQuery(job *bigquery.Job) bool {
	cfg, err := job.Config()
	if err != nil {
		return false
	}
	q, ok := cfg.(*bigquery.QueryConfig)
	return ok && q.Labels["data_source_id"] == "scheduled_query"
}
