package marquez

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// The trigger polls Marquez and reports failed job runs as typed events. It only ever reads. Which triggers run, and their parameters, comes from the runner's own local policy, never from Marmot.

const (
	triggerJobRunFailed = "job_run_failed"

	defaultIntervalMinutes = 5
	maxIntervalMinutes     = 60
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name:        triggerJobRunFailed,
		Version:     1,
		Title:       "Job run failed",
		Description: "Polls Marquez and fires once for each run that is a watched job's latest run and ended FAILED. A later failed run fires again; a newer run that does not fail clears it.",
		Targets:     []pluginsdk.TargetKind{kindJob},
		Params: []pluginsdk.ToolParam{
			{Name: "namespaces", Description: "Namespaces whose jobs to watch. Defaults to every namespace", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: maxNameLength},
			{Name: "jobs", Description: "Jobs to watch, by Marquez name or simple name. Defaults to every job in the watched namespaces", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: maxNameLength},
			{Name: "interval_minutes", Description: "Minutes between polls. Defaults to 5", Type: pluginsdk.ParamInt, Min: 1, Max: maxIntervalMinutes},
		},
	}}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec { return TriggerSpecs() }

// Watch polls Marquez until ctx ends, emitting an event for each new failed run.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerJobRunFailed {
		return fmt.Errorf("unknown trigger %q", trigger)
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return err
	}
	w := newWatch(newClientFor(ctx, config), config.PageSize, params)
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
			// A failed poll is retried at the next tick, so a blip in Marquez does not end the watch.
			log.Warn().Err(err).Msg("Polling Marquez failed")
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
	pageSize   int
	namespaces []string
	jobs       []string
	// active holds the fingerprints already reported that still hold, so each failed run is reported once.
	active map[string]bool
}

func newWatch(c *client, pageSize int, params map[string]any) *watch {
	w := &watch{c: c, pageSize: pageSize, active: map[string]bool{}}
	if v, ok := params["namespaces"].([]string); ok {
		w.namespaces = v
	}
	if v, ok := params["jobs"].([]string); ok {
		w.jobs = v
	}
	return w
}

// poll reads every watched job once and emits the failed latest runs not yet reported.
func (w *watch) poll(ctx context.Context, now time.Time, emit func(pluginsdk.TriggerEvent) error) error {
	namespaces := w.namespaces
	if len(namespaces) == 0 {
		all, err := w.c.listNamespaces(ctx, w.pageSize)
		if err != nil {
			return fmt.Errorf("listing Marquez namespaces: %w", err)
		}
		for _, ns := range all {
			namespaces = append(namespaces, ns.Name)
		}
	}
	holding := map[string]bool{}
	for _, ns := range namespaces {
		jobs, err := w.c.listJobs(ctx, ns, w.pageSize)
		if err != nil {
			return fmt.Errorf("listing the jobs of Marquez namespace %s: %w", ns, err)
		}
		for _, j := range jobs {
			if len(w.jobs) > 0 && !slices.Contains(w.jobs, j.Name) && !slices.Contains(w.jobs, j.SimpleName) {
				continue
			}
			ev, ok := failedRunEvent(j, now)
			if !ok {
				continue
			}
			holding[ev.Fingerprint] = true
			if w.active[ev.Fingerprint] {
				continue
			}
			if err := emit(ev); err != nil {
				return fmt.Errorf("emitting an event for job %s: %w", j.Name, err)
			}
			w.active[ev.Fingerprint] = true
		}
	}
	// A failure that is no longer the latest run clears.
	for fp := range w.active {
		if !holding[fp] {
			delete(w.active, fp)
		}
	}
	return nil
}

// failedRunEvent is the event a job's latest run raises when it failed.
func failedRunEvent(j job, now time.Time) (pluginsdk.TriggerEvent, bool) {
	r := j.LatestRun
	if r == nil || r.State != "FAILED" {
		return pluginsdk.TriggerEvent{}, false
	}
	facts := map[string]any{"namespace": clip(j.Namespace), "job": clip(j.Name), "run_id": clip(r.ID), "state": r.State}
	if r.EndedAt != nil {
		facts["ended_at"] = *r.EndedAt
	}
	detail := ""
	if e := facetMap(r.Facets, "errorMessage"); e != nil {
		detail, _ = e["message"].(string)
	}
	return pluginsdk.TriggerEvent{
		Trigger:    triggerJobRunFailed,
		Target:     pluginsdk.TriggerTarget{Kind: kindJob, Namespace: targetPart(j.Namespace), Name: targetPart(j.Name)},
		Facts:      facts,
		ObservedAt: now,
		// The run id is part of the fingerprint, so each failed run is its own event.
		Fingerprint: pluginsdk.TriggerFingerprint(triggerJobRunFailed, j.Namespace, j.Name, r.ID),
		Detail:      detail,
	}, true
}

// targetPart makes a name fit an event target, which is printable ASCII without spaces: anything else becomes an underscore. The exact name is in the event's facts.
func targetPart(s string) string {
	out := strings.Map(func(r rune) rune {
		if r <= ' ' || r > '~' {
			return '_'
		}
		return r
	}, s)
	if len(out) > 253 {
		out = out[:253]
	}
	return out
}

// clip bounds a string fact.
func clip(s string) string {
	if len(s) > pluginsdk.MaxTriggerFactLength {
		return strings.ToValidUTF8(s[:pluginsdk.MaxTriggerFactLength], "")
	}
	return s
}
