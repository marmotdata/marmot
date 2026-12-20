package posthog

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Triggers poll PostHog and report what changed as typed events. They only ever read. Which triggers run, and their parameters, comes from the runner's own local policy, never from Marmot.

const (
	triggerEventCreated      = "event_definition_created"
	triggerBatchExportFailed = "batch_export_failed"

	kindBatchExport pluginsdk.TargetKind = "posthog/batchexport"

	defaultIntervalMinutes = 15
	maxIntervalMinutes     = 1440
	maxFactLength          = pluginsdk.MaxTriggerFactLength
)

// failedRunStatuses are the batch export run statuses that mean a run did not deliver its data.
var failedRunStatuses = []string{"Failed", "FailedRetryable", "FailedBilling", "TimedOut", "Terminated"}

var projectsParam = pluginsdk.ToolParam{Name: "projects", Description: "Projects to watch, by ID or name. Defaults to the pipeline's projects, or every project the key can see", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 256}

func intervalParam(def int) pluginsdk.ToolParam {
	return pluginsdk.ToolParam{Name: "interval_minutes", Description: fmt.Sprintf("Minutes between polls. Defaults to %d", def), Type: pluginsdk.ParamInt, Min: 1, Max: maxIntervalMinutes}
}

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{
		{
			Name:        triggerEventCreated,
			Version:     1,
			Title:       "New event appeared",
			Description: "Polls PostHog and fires once when an event that was not there when the watch started is first seen in a watched project, such as a new event an app started sending. Events already defined at the start never fire.",
			Targets:     []pluginsdk.TargetKind{kindEvent},
			Params: []pluginsdk.ToolParam{
				projectsParam,
				{Name: "undocumented_only", Description: "Fire only for events that have no description yet. Defaults to false", Type: pluginsdk.ParamBool},
				intervalParam(defaultIntervalMinutes),
			},
		},
		{
			Name:        triggerBatchExportFailed,
			Version:     1,
			Title:       "Batch export failed",
			Description: "Polls PostHog and fires once per failed run when a batch export's most recent finished run failed, timed out or was stopped. A later failed run fires again.",
			Targets:     []pluginsdk.TargetKind{kindBatchExport},
			Params:      []pluginsdk.ToolParam{projectsParam, intervalParam(defaultIntervalMinutes)},
		},
	}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch polls PostHog until ctx ends, emitting an event for each change the trigger reports.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerEventCreated && trigger != triggerBatchExportFailed {
		return fmt.Errorf("unknown trigger %q", trigger)
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return err
	}
	c, err := s.client(ctx, config)
	if err != nil {
		return err
	}
	w := newWatch(c, config, trigger, params)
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
			// A failed poll is retried at the next tick, so a blip in PostHog's API does not end the watch.
			log.Warn().Err(err).Str("trigger", trigger).Msg("Polling PostHog failed")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

type watch struct {
	c                *client
	pageSize         int
	trigger          string
	projects         []string
	undocumentedOnly bool
	// known holds, per project, the event definitions seen so far; a project is absent until its first poll sets the baseline.
	known map[int64]map[string]bool
	// reported holds the failed runs already reported.
	reported map[string]bool
}

func newWatch(c *client, config *Config, trigger string, params map[string]any) *watch {
	w := &watch{c: c, pageSize: config.PageSize, trigger: trigger, projects: config.Projects, known: map[int64]map[string]bool{}, reported: map[string]bool{}}
	if v, ok := params["projects"].([]string); ok && len(v) > 0 {
		w.projects = v
	}
	if v, ok := params["undocumented_only"].(bool); ok {
		w.undocumentedOnly = v
	}
	return w
}

func (w *watch) poll(ctx context.Context, now time.Time, emit func(pluginsdk.TriggerEvent) error) error {
	ps, _, err := projects(ctx, w.c, w.pageSize, w.projects)
	if err != nil {
		return err
	}
	for _, p := range ps {
		var err error
		if w.trigger == triggerEventCreated {
			err = w.pollEvents(ctx, p, now, emit)
		} else {
			err = w.pollExports(ctx, p, now, emit)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (w *watch) pollEvents(ctx context.Context, p project, now time.Time, emit func(pluginsdk.TriggerEvent) error) error {
	events, err := w.c.listEventDefinitions(ctx, p.ID, w.pageSize)
	if err != nil {
		return fmt.Errorf("listing event definitions of PostHog project %s: %w", p.Name, err)
	}
	known, baseline := w.known[p.ID]
	if !baseline {
		known = map[string]bool{}
		for _, ev := range events {
			known[ev.ID] = true
		}
		w.known[p.ID] = known
		return nil
	}
	for _, ev := range events {
		if known[ev.ID] {
			continue
		}
		documented := deref(ev.Description) != ""
		if w.undocumentedOnly && documented {
			known[ev.ID] = true
			continue
		}
		event := pluginsdk.TriggerEvent{
			Trigger: triggerEventCreated,
			Target:  pluginsdk.TriggerTarget{Kind: kindEvent, Namespace: strconv.FormatInt(p.ID, 10), Name: ev.ID},
			Facts: map[string]any{
				"event_name": fact(ev.Name),
				"project":    fact(p.Name),
				"documented": documented,
				"verified":   ev.Verified,
			},
			ObservedAt:  now,
			Fingerprint: pluginsdk.TriggerFingerprint(triggerEventCreated, strconv.FormatInt(p.ID, 10), ev.ID),
		}
		if err := emit(event); err != nil {
			return fmt.Errorf("emitting an event for %q: %w", ev.Name, err)
		}
		known[ev.ID] = true
	}
	return nil
}

func (w *watch) pollExports(ctx context.Context, p project, now time.Time, emit func(pluginsdk.TriggerEvent) error) error {
	exports, err := w.c.listBatchExports(ctx, p.ID, w.pageSize)
	if err != nil {
		return fmt.Errorf("listing batch exports of PostHog project %s: %w", p.Name, err)
	}
	for _, be := range exports {
		run, ok := latestFinishedRun(be.LatestRuns)
		if !ok || !slices.Contains(failedRunStatuses, run.Status) || w.reported[run.ID] {
			continue
		}
		facts := map[string]any{
			"batch_export":     fact(be.Name),
			"project":          fact(p.Name),
			"destination_type": fact(be.Destination.Type),
			"status":           run.Status,
			"run_id":           fact(run.ID),
			"paused":           be.Paused,
		}
		if run.FinishedAt != nil {
			facts["finished_at"] = fact(*run.FinishedAt)
		}
		event := pluginsdk.TriggerEvent{
			Trigger:     triggerBatchExportFailed,
			Target:      pluginsdk.TriggerTarget{Kind: kindBatchExport, Namespace: strconv.FormatInt(p.ID, 10), Name: be.ID},
			Facts:       facts,
			ObservedAt:  now,
			Fingerprint: pluginsdk.TriggerFingerprint(triggerBatchExportFailed, be.ID, run.ID),
			// The error text comes from the destination and PostHog, so the host treats it as untrusted detail.
			Detail: deref(run.LatestError),
		}
		if err := emit(event); err != nil {
			return fmt.Errorf("emitting an event for batch export %s: %w", be.Name, err)
		}
		w.reported[run.ID] = true
	}
	return nil
}

// latestFinishedRun is the newest run that is not still going; PostHog lists runs newest first.
func latestFinishedRun(runs []batchExportRun) (batchExportRun, bool) {
	for _, r := range runs {
		if r.Status != "Running" && r.Status != "Starting" && r.Status != "ContinuedAsNew" {
			return r, true
		}
	}
	return batchExportRun{}, false
}

// fact bounds a string fact to what an event may carry, with control characters replaced.
func fact(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	if len(s) > maxFactLength {
		s = strings.ToValidUTF8(s[:maxFactLength], "")
	}
	return strings.TrimSpace(s)
}
