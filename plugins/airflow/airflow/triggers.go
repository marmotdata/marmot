package airflow

import (
	"context"
	"fmt"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Triggers poll Airflow and report DAG runs that fail as typed events. They only ever read. Which triggers run, and their parameters, comes from the runner's own local policy, never from Marmot.

const (
	triggerDAGRunFailed = "dag_run_failed"
	conditionFailed     = "failed"

	defaultIntervalMinutes = 5
	maxIntervalMinutes     = 60
	// pollSize is how many of the newest failed runs one poll reads per DAG.
	pollSize = 100
	// pollOverlap is how far back each poll reaches past the previous one, so a run whose end Airflow records late, or a clock a little behind, is not missed.
	pollOverlap = 10 * time.Minute
	// seenFor is how long a reported run is remembered, well past the overlap, so it is never reported twice.
	seenFor = 24 * time.Hour
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{
		{
			Name:        triggerDAGRunFailed,
			Version:     1,
			Title:       "DAG run failed",
			Description: "Polls Airflow and fires once for each run of a watched DAG that ends failed. A run that is cleared and fails again fires again. Runs that ended before the watch started are not reported.",
			Targets:     []pluginsdk.TargetKind{kindDAGRun},
			Conditions:  []string{conditionFailed},
			Params: []pluginsdk.ToolParam{
				{Name: "dags", Description: "IDs of the DAGs to watch. Defaults to every DAG the account can read", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 250, Pattern: dagIDParam.Pattern},
				{Name: "interval_minutes", Description: "Minutes between polls. Defaults to 5", Type: pluginsdk.ParamInt, Min: 1, Max: maxIntervalMinutes},
			},
		},
	}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch polls Airflow until ctx ends, emitting an event for each DAG run that newly fails.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerDAGRunFailed {
		return fmt.Errorf("unknown trigger %q", trigger)
	}
	config, err := parseConfig(rawConfig)
	if err != nil {
		return err
	}
	w := newWatch(clientFor(config), params, time.Now())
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
			// A failed poll is retried at the next tick, reaching back to the last good one, so a blip in Airflow's API neither ends the watch nor loses a failure.
			log.Warn().Err(err).Msg("Polling Airflow failed")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

type watch struct {
	c    *Client
	dags []string
	// since is when the watch started: runs that ended earlier are history, not news.
	since time.Time
	// last is when the last poll that read every watched DAG ran.
	last time.Time
	// seen holds the fingerprints already reported and when, so each failure is reported once.
	seen map[string]time.Time
}

func newWatch(c *Client, params map[string]any, now time.Time) *watch {
	w := &watch{c: c, since: now, seen: map[string]time.Time{}}
	if v, ok := params["dags"].([]string); ok {
		w.dags = v
	}
	return w
}

// poll reads the runs that failed since the last good poll, less the overlap, and emits those not yet reported.
func (w *watch) poll(ctx context.Context, now time.Time, emit func(pluginsdk.TriggerEvent) error) error {
	from := w.since
	if !w.last.IsZero() && w.last.Add(-pollOverlap).After(from) {
		from = w.last.Add(-pollOverlap)
	}
	dags := w.dags
	if len(dags) == 0 {
		// ~ is every DAG the account can read.
		dags = []string{"~"}
	}
	for _, dagID := range dags {
		runs, err := w.c.listRuns(ctx, dagID, runQuery{State: "failed", EndDateGTE: from, Limit: pollSize, ByEndDate: true})
		if err != nil {
			return fmt.Errorf("listing failed runs of %s: %w", dagID, err)
		}
		for _, r := range runs {
			if r.State != "failed" || r.EndDate == nil {
				continue
			}
			if r.DagID == "" {
				r.DagID = dagID
			}
			ended, err := time.Parse(time.RFC3339Nano, *r.EndDate)
			if err != nil || ended.Before(w.since) {
				continue
			}
			ev := runEvent(r, now)
			if _, done := w.seen[ev.Fingerprint]; done {
				continue
			}
			if err := emit(ev); err != nil {
				return fmt.Errorf("emitting an event for run %s of %s: %w", r.DagRunID, r.DagID, err)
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

// runEvent describes one failed run. The end time is part of the fingerprint, so a run that is cleared and fails again is its own event.
func runEvent(r runInfo, now time.Time) pluginsdk.TriggerEvent {
	facts := map[string]any{
		"condition": conditionFailed,
		"dag_id":    r.DagID,
		"run_id":    r.DagRunID,
		"state":     r.State,
		"end_date":  str(r.EndDate),
	}
	for k, v := range map[string]*string{"run_type": &r.RunType, "logical_date": r.LogicalDate, "start_date": r.StartDate} {
		if s := str(v); s != "" {
			facts[k] = s
		}
	}
	return pluginsdk.TriggerEvent{
		Trigger:     triggerDAGRunFailed,
		Target:      pluginsdk.TriggerTarget{Kind: kindDAGRun, Namespace: r.DagID, Name: r.DagRunID},
		Facts:       facts,
		ObservedAt:  now,
		Fingerprint: pluginsdk.TriggerFingerprint(triggerDAGRunFailed, r.DagID, r.DagRunID, str(r.EndDate)),
	}
}
