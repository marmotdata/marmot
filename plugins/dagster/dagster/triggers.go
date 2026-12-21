package dagster

import (
	"context"
	"fmt"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Triggers poll Dagster and report runs that fail as typed events. They only ever read. Which triggers run, and their parameters, comes from the runner's own local policy, never from Marmot.

const (
	triggerRunFailed = "run_failed"
	conditionFailure = "failure"

	defaultIntervalMinutes = 5
	maxIntervalMinutes     = 60
	// pollSize is how many of the newest failed runs one poll reads per job.
	pollSize = 100
	// pollOverlap is how far back each poll reaches past the previous one, so a run whose end Dagster records late, or a clock a little behind, is not missed.
	pollOverlap = 10 * time.Minute
	// seenFor is how long a reported run is remembered, well past the overlap, so it is never reported twice.
	seenFor = 24 * time.Hour
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{
		{
			Name:        triggerRunFailed,
			Version:     1,
			Title:       "Run failed",
			Description: "Polls Dagster and fires once for each run of a watched job that ends with status FAILURE, including a re-execution that fails again. Runs that ended before the watch started are not reported.",
			Targets:     []pluginsdk.TargetKind{kindRun},
			Conditions:  []string{conditionFailure},
			Params: []pluginsdk.ToolParam{
				{Name: "jobs", Description: "Names of the jobs to watch. Defaults to every job in the code locations the plugin reads", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 250, Pattern: jobParam.Pattern},
				{Name: "interval_minutes", Description: "Minutes between polls. Defaults to 5", Type: pluginsdk.ParamInt, Min: 1, Max: maxIntervalMinutes},
			},
		},
	}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch polls Dagster until ctx ends, emitting an event for each run that newly fails.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerRunFailed {
		return fmt.Errorf("unknown trigger %q", trigger)
	}
	config, err := parseConfig(rawConfig)
	if err != nil {
		return err
	}
	w := newWatch(clientFor(config), config.CodeLocations, params, time.Now())
	interval := time.Duration(defaultIntervalMinutes) * time.Minute
	if n, ok := params["interval_minutes"].(int64); ok && n > 0 {
		interval = time.Duration(n) * time.Minute
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := w.poll(ctx, time.Now(), emit); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			// A failed poll is retried at the next tick, reaching back to the last good one, so a blip in Dagster's API neither ends the watch nor loses a failure.
			log.Warn().Err(err).Msg("Polling Dagster failed")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

type watch struct {
	c         *Client
	jobs      []string
	locations []string
	// since is when the watch started: runs that ended earlier are history, not news.
	since time.Time
	// last is when the last poll that read every watched job ran.
	last time.Time
	// seen holds the fingerprints already reported and when, so each failure is reported once.
	seen map[string]time.Time
}

func newWatch(c *Client, locations []string, params map[string]any, now time.Time) *watch {
	w := &watch{c: c, locations: locations, since: now, seen: map[string]time.Time{}}
	if v, ok := params["jobs"].([]string); ok {
		w.jobs = v
	}
	return w
}

func (w *watch) locationWatched(r runInfo) bool {
	if len(w.locations) == 0 || r.RepositoryOrigin == nil {
		return true
	}
	for _, l := range w.locations {
		if l == r.RepositoryOrigin.RepositoryLocationName {
			return true
		}
	}
	return false
}

// poll reads the runs that failed since the last good poll, less the overlap, and emits those not yet reported.
func (w *watch) poll(ctx context.Context, now time.Time, emit func(pluginsdk.TriggerEvent) error) error {
	from := w.since
	if !w.last.IsZero() && w.last.Add(-pollOverlap).After(from) {
		from = w.last.Add(-pollOverlap)
	}
	jobs := w.jobs
	if len(jobs) == 0 {
		// An empty job filter is every job.
		jobs = []string{""}
	}
	for _, job := range jobs {
		f := runFilter{Job: job, Statuses: []string{"FAILURE"}, UpdatedAfter: float64(from.UnixNano()) / 1e9}
		runs, err := w.c.listRuns(ctx, f, pollSize)
		if err != nil {
			if job == "" {
				return fmt.Errorf("listing failed runs: %w", err)
			}
			return fmt.Errorf("listing failed runs of %s: %w", job, err)
		}
		for _, r := range runs {
			if r.Status != "FAILURE" || r.EndTime == nil || (job != "" && r.JobName != job) || !w.locationWatched(r) {
				continue
			}
			ended, ok := secondsToTime(r.EndTime)
			if !ok || ended.Before(w.since) {
				continue
			}
			ev := runFailedEvent(r, now)
			if _, done := w.seen[ev.Fingerprint]; done {
				continue
			}
			if err := emit(ev); err != nil {
				return fmt.Errorf("emitting an event for run %s of %s: %w", r.RunID, r.JobName, err)
			}
			w.seen[ev.Fingerprint] = now
		}
	}
	w.last = now
	for fp, at := range w.seen {
		if now.Sub(at) > seenFor {
			delete(w.seen, fp)
		}
	}
	return nil
}

// runFailedEvent describes one failed run. A re-execution is a run of its own, so it fires its own event.
func runFailedEvent(r runInfo, now time.Time) pluginsdk.TriggerEvent {
	facts := map[string]any{
		"condition": conditionFailure,
		"job":       r.JobName,
		"run_id":    r.RunID,
		"status":    r.Status,
		"end_time":  epochSeconds(r.EndTime),
	}
	if s := epochSeconds(r.StartTime); s != "" {
		facts["start_time"] = s
	}
	if r.RepositoryOrigin != nil {
		facts["code_location"] = r.RepositoryOrigin.RepositoryLocationName
	}
	if r.ParentRunID != nil {
		facts["parent_run_id"] = *r.ParentRunID
	}
	if steps := failedSteps(&r); len(steps) > 0 {
		facts["failed_steps"] = clip(strings.Join(steps, ", "), 200)
	}
	for _, t := range r.Tags {
		if t.Key == "dagster/failure_reason" {
			facts["failure_reason"] = clip(t.Value, 200)
		}
	}
	return pluginsdk.TriggerEvent{
		Trigger:     triggerRunFailed,
		Target:      pluginsdk.TriggerTarget{Kind: kindRun, Namespace: r.JobName, Name: r.RunID},
		Facts:       facts,
		ObservedAt:  now,
		Fingerprint: pluginsdk.TriggerFingerprint(triggerRunFailed, r.JobName, r.RunID, formatSeconds(r.EndTime)),
	}
}
