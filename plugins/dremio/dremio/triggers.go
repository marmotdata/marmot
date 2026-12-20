package dremio

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Triggers poll Dremio and report failed reflection refreshes and failed jobs on watched datasets as typed events. They only ever read. Which triggers run, and their parameters, comes from the runner's own local policy, never from Marmot.

const (
	triggerDatasetFailing = "dataset_failing"

	conditionReflectionFailed = "reflection_failed"
	conditionJobFailed        = "job_failed"

	defaultIntervalMinutes = 5
	maxIntervalMinutes     = 60
	// jobsPerPoll caps the failed jobs one poll reads.
	jobsPerPoll = 200
)

var failingConditions = []string{conditionReflectionFailed, conditionJobFailed}

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{
		{
			Name:        triggerDatasetFailing,
			Version:     1,
			Title:       "Dataset failing",
			Description: "Polls Dremio and fires when a reflection on a watched dataset fails to refresh, once per new failure, and once for each failed job that queried a watched dataset. A reflection that refreshes again clears its failure.",
			Targets:     []pluginsdk.TargetKind{kindReflection, kindJob},
			Conditions:  failingConditions,
			Params: []pluginsdk.ToolParam{
				{Name: "datasets", Description: "Paths of the datasets to watch, levels joined by dots. A source, space or folder covers everything in it", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 1024},
				{Name: "conditions", Description: "Conditions to report. Defaults to both", Type: pluginsdk.ParamEnumList, MaxItems: len(failingConditions), Enum: failingConditions},
				{Name: "interval_minutes", Description: "Minutes between polls. Defaults to 5", Type: pluginsdk.ParamInt, Min: 1, Max: maxIntervalMinutes},
			},
		},
	}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec { return TriggerSpecs() }

// Watch polls Dremio until ctx ends, emitting an event for each new failure.
func (s *Source) Watch(ctx context.Context, raw pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerDatasetFailing {
		return fmt.Errorf("unknown trigger %q", trigger)
	}
	config, err := loadConfig(raw)
	if err != nil {
		return err
	}
	c, err := s.newClient(ctx, config)
	if err != nil {
		return err
	}
	w, err := newWatch(c, config, params, time.Now())
	if err != nil {
		return err
	}
	interval := time.Duration(defaultIntervalMinutes) * time.Minute
	if n, ok := params["interval_minutes"].(int64); ok {
		interval = time.Duration(n) * time.Minute
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := w.poll(ctx, time.Now(), emit); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			// A failed poll is retried at the next tick, so a blip in Dremio does not end the watch.
			log.Warn().Err(err).Msg("Polling Dremio failed")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

type watch struct {
	c          *client
	cfg        *Config
	datasets   [][]string
	conditions []string
	// active holds the fingerprints of reflection failures already reported that still hold.
	active map[string]bool
	// since is the submission time from which failed jobs are reported, so a new watch does not replay history.
	since time.Time
	// reported holds the failed jobs already reported.
	reported map[string]bool
}

func newWatch(c *client, cfg *Config, params map[string]any, now time.Time) (*watch, error) {
	w := &watch{c: c, cfg: cfg, conditions: failingConditions, active: map[string]bool{}, reported: map[string]bool{}, since: now.UTC()}
	if v, ok := params["datasets"].([]string); ok {
		for _, d := range v {
			p, ok := splitDotted(d)
			if !ok {
				return nil, fmt.Errorf("datasets: %q is not a Dremio path", d)
			}
			w.datasets = append(w.datasets, p)
		}
	}
	if len(w.datasets) == 0 {
		return nil, fmt.Errorf("datasets: name at least one dataset, folder, space or source to watch")
	}
	if v, ok := params["conditions"].([]string); ok && len(v) > 0 {
		w.conditions = v
	}
	return w, nil
}

func (w *watch) watched(path []string) bool {
	return slices.ContainsFunc(w.datasets, func(p []string) bool { return hasPrefix(path, p) })
}

func (w *watch) poll(ctx context.Context, now time.Time, emit func(pluginsdk.TriggerEvent) error) error {
	if slices.Contains(w.conditions, conditionReflectionFailed) {
		if err := w.pollReflections(ctx, now, emit); err != nil {
			return err
		}
	}
	if slices.Contains(w.conditions, conditionJobFailed) {
		if err := w.pollJobs(ctx, now, emit); err != nil {
			return err
		}
	}
	return nil
}

// reflectionFailing reports whether a reflection's last refreshes failed: Dremio counts consecutive failures and resets the count when a refresh succeeds.
func reflectionFailing(r reflection) bool {
	return r.Enabled && (r.failures() > 0 || r.Status.CombinedStatus == "FAILED" || r.Status.Refresh == "GIVEN_UP")
}

func (w *watch) pollReflections(ctx context.Context, now time.Time, emit func(pluginsdk.TriggerEvent) error) error {
	type watchedReflection struct {
		r    reflection
		path []string
	}
	var refs []watchedReflection
	seen := map[string]bool{}
	for _, p := range w.datasets {
		datasets, err := w.c.datasetsUnder(ctx, p)
		if err != nil {
			return fmt.Errorf("listing the datasets of %s: %w", dottedPath(p), err)
		}
		for _, ds := range datasets {
			if seen[ds.ID] {
				continue
			}
			seen[ds.ID] = true
			list, err := w.c.datasetReflections(ctx, ds.ID)
			if err != nil {
				return fmt.Errorf("reading the reflections of %s: %w", dottedPath(ds.Path), err)
			}
			for _, r := range list {
				refs = append(refs, watchedReflection{r: r, path: ds.Path})
			}
		}
	}
	holding := map[string]bool{}
	for _, wr := range refs {
		r, path := wr.r, wr.path
		if !reflectionFailing(r) {
			continue
		}
		// Each further failure raises the count, so it is a new event; a success resets the count and clears it.
		fp := pluginsdk.TriggerFingerprint(triggerDatasetFailing, conditionReflectionFailed, r.ID, strconv.FormatInt(r.failures(), 10))
		holding[fp] = true
		if w.active[fp] {
			continue
		}
		ev := pluginsdk.TriggerEvent{
			Target: pluginsdk.TriggerTarget{Kind: kindReflection, Namespace: truncate(dottedPath(path), 253), Name: r.ID},
			Facts: map[string]any{
				"condition":       conditionReflectionFailed,
				"dataset":         truncate(dottedPath(path), pluginsdk.MaxTriggerFactLength),
				"reflection_name": truncate(r.Name, pluginsdk.MaxTriggerFactLength),
				"reflection_type": r.Type,
				"failure_count":   r.failures(),
				"status":          r.Status.CombinedStatus,
				"refresh":         r.Status.Refresh,
			},
			ObservedAt:  now,
			Fingerprint: fp,
			Detail:      r.Status.LastFailureMessage,
		}
		if err := emit(ev); err != nil {
			return fmt.Errorf("emitting an event for reflection %s: %w", r.ID, err)
		}
		w.active[fp] = true
	}
	for fp := range w.active {
		if !holding[fp] {
			delete(w.active, fp)
		}
	}
	return nil
}

// pollJobs reads failed jobs submitted since the watch began from the recent jobs table and reports each that queried a watched dataset once.
func (w *watch) pollJobs(ctx context.Context, now time.Time, emit func(pluginsdk.TriggerEvent) error) error {
	sql := fmt.Sprintf("/* marmot:watch_failed_jobs */ SELECT job_id, user_name, query_type, queried_datasets, error_msg, submitted_ts FROM %s WHERE status = 'FAILED' AND submitted_ts >= TIMESTAMP '%s' ORDER BY submitted_ts DESC LIMIT %d",
		w.c.jobsTable(), w.since.Format("2006-01-02 15:04:05.000"), jobsPerPoll)
	res, err := w.c.rows(ctx, sql, w.cfg.queryTimeout(), jobsPerPoll)
	if err != nil {
		return err
	}
	// Only jobs still in the newest failures can come back, so the rest are forgotten.
	inWindow := map[string]bool{}
	defer func() {
		for id := range w.reported {
			if !inWindow[id] {
				delete(w.reported, id)
			}
		}
	}()
	for _, r := range res.Rows {
		id, _ := r["job_id"].(string)
		inWindow[id] = true
		if id == "" || w.reported[id] {
			continue
		}
		raw, _ := r["queried_datasets"].(string)
		queried, ok := splitDatasetList(raw)
		if !ok {
			continue
		}
		i := slices.IndexFunc(queried, w.watched)
		if i < 0 {
			continue
		}
		user, _ := r["user_name"].(string)
		queryType, _ := r["query_type"].(string)
		detail, _ := r["error_msg"].(string)
		ev := pluginsdk.TriggerEvent{
			Target: pluginsdk.TriggerTarget{Kind: kindJob, Name: id},
			Facts: map[string]any{
				"condition":  conditionJobFailed,
				"dataset":    truncate(dottedPath(queried[i]), pluginsdk.MaxTriggerFactLength),
				"user":       truncate(user, pluginsdk.MaxTriggerFactLength),
				"query_type": truncate(queryType, pluginsdk.MaxTriggerFactLength),
			},
			ObservedAt:  now,
			Fingerprint: pluginsdk.TriggerFingerprint(triggerDatasetFailing, conditionJobFailed, id),
			Detail:      detail,
		}
		if err := emit(ev); err != nil {
			return fmt.Errorf("emitting an event for job %s: %w", id, err)
		}
		w.reported[id] = true
	}
	return nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
