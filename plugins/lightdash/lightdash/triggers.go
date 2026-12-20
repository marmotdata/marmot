package lightdash

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Triggers poll Lightdash and report failed scheduled deliveries and new content validation errors, as typed events. They only ever read. Which triggers run, and their parameters, comes from the runner's own local policy, never from Marmot.

const (
	triggerDeliveryFailed  = "delivery_failed"
	triggerValidationError = "validation_error"
	conditionRunFailed     = "run_failed"
	conditionInvalid       = "content_invalid"

	defaultIntervalMinutes = 10
	maxIntervalMinutes     = 120
)

// failedRunStatuses are the scheduler run statuses that mean a delivery did not fully go out.
var failedRunStatuses = []string{"failed", "partial_failure"}

var intervalParam = pluginsdk.ToolParam{Name: "interval_minutes", Description: "Minutes between polls. Defaults to 10", Type: pluginsdk.ParamInt, Min: 1, Max: maxIntervalMinutes}

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{
		{
			Name:        triggerDeliveryFailed,
			Version:     1,
			Title:       "Scheduled delivery failed",
			Description: "Polls Lightdash and fires once for each failed or partly failed run of a scheduled delivery that happens while the trigger runs, read from the latest 100 runs of each project.",
			Targets:     []pluginsdk.TargetKind{kindScheduler},
			Conditions:  []string{conditionRunFailed},
			Params:      []pluginsdk.ToolParam{intervalParam},
		},
		{
			Name:        triggerValidationError,
			Version:     1,
			Title:       "Validation error",
			Description: "Polls Lightdash's content validation results and fires once for each error. An error that clears and comes back fires again.",
			Targets:     []pluginsdk.TargetKind{kindChart, kindDashboard, kindProject},
			Conditions:  []string{conditionInvalid},
			Params:      []pluginsdk.ToolParam{intervalParam},
		},
	}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch polls Lightdash until ctx ends, emitting an event for each new failure or error.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerDeliveryFailed && trigger != triggerValidationError {
		return fmt.Errorf("unknown trigger %q", trigger)
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return err
	}
	interval := time.Duration(defaultIntervalMinutes) * time.Minute
	if n, ok := params["interval_minutes"].(int64); ok {
		interval = time.Duration(n) * time.Minute
	}
	w := newWatch(s.client(ctx, config), config, trigger, time.Now().Add(-interval))

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := w.poll(ctx, time.Now(), emit); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			// A failed poll is retried at the next tick, so a blip in Lightdash's API does not end the watch.
			log.Warn().Err(err).Msg("Polling Lightdash failed")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

type watch struct {
	c       *client
	config  *Config
	trigger string
	// since is the earliest run time a failed delivery is reported for, so runs that failed before the watch started do not all fire at once.
	since time.Time
	// active holds the fingerprints already reported that still hold, so each failure is reported once.
	active map[string]bool
}

func newWatch(c *client, config *Config, trigger string, since time.Time) *watch {
	return &watch{c: c, config: config, trigger: trigger, since: since, active: map[string]bool{}}
}

// projects lists the projects in scope, as discovery picks them.
func (w *watch) projects(ctx context.Context) ([]orgProject, error) {
	all, err := w.c.listProjects(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing Lightdash projects: %w", err)
	}
	var out []orgProject
	for _, p := range all {
		if p.Type == previewProject && !w.config.IncludePreviewProjects {
			continue
		}
		if len(w.config.Projects) > 0 && !slices.ContainsFunc(w.config.Projects, func(want string) bool { return matches(want, p.ProjectUUID, p.Name) }) {
			continue
		}
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ProjectUUID < out[j].ProjectUUID })
	return out, nil
}

// poll reads every project once and emits each failure not yet reported.
func (w *watch) poll(ctx context.Context, now time.Time, emit func(pluginsdk.TriggerEvent) error) error {
	projects, err := w.projects(ctx)
	if err != nil {
		return err
	}
	var events []pluginsdk.TriggerEvent
	for _, p := range projects {
		switch w.trigger {
		case triggerDeliveryFailed:
			runs, err := w.c.schedulerRuns(ctx, p.ProjectUUID)
			if err != nil {
				return fmt.Errorf("listing scheduler runs of project %s: %w", p.Name, err)
			}
			for _, r := range runs {
				if ev, ok := w.deliveryEvent(p, r, now); ok {
					events = append(events, ev)
				}
			}
		case triggerValidationError:
			errs, err := w.c.validationResults(ctx, p.ProjectUUID)
			if err != nil {
				return fmt.Errorf("reading validation results of project %s: %w", p.Name, err)
			}
			for _, e := range errs {
				events = append(events, validationEvent(p, e, now))
			}
		}
	}
	holding := map[string]bool{}
	for _, ev := range events {
		holding[ev.Fingerprint] = true
		if w.active[ev.Fingerprint] {
			continue
		}
		if err := emit(ev); err != nil {
			return fmt.Errorf("emitting an event for %s: %w", ev.Target.Name, err)
		}
		w.active[ev.Fingerprint] = true
	}
	// What no longer holds clears: a validation error that comes back fires again, and the set of failed runs stays bounded to the latest page.
	for fp := range w.active {
		if !holding[fp] {
			delete(w.active, fp)
		}
	}
	return nil
}

// deliveryEvent returns the event a failed run scheduled since the watch started raises.
func (w *watch) deliveryEvent(p orgProject, r schedulerRun, now time.Time) (pluginsdk.TriggerEvent, bool) {
	if !slices.Contains(failedRunStatuses, strings.ToLower(r.RunStatus)) {
		return pluginsdk.TriggerEvent{}, false
	}
	if at, err := time.Parse(time.RFC3339, r.ScheduledTime); err == nil && at.Before(w.since) {
		return pluginsdk.TriggerEvent{}, false
	}
	facts := map[string]any{
		"condition":    conditionRunFailed,
		"run_status":   strings.ToLower(r.RunStatus),
		"run_id":       r.RunID,
		"project_uuid": p.ProjectUUID,
	}
	setFact(facts, "scheduled_time", r.ScheduledTime)
	setFact(facts, "resource_type", r.ResourceType)
	setFact(facts, "resource_uuid", r.ResourceUUID)
	setFact(facts, "format", r.Format)
	return pluginsdk.TriggerEvent{
		Target:     pluginsdk.TriggerTarget{Kind: kindScheduler, Name: r.SchedulerUUID},
		Facts:      facts,
		ObservedAt: now,
		// Each run is its own event.
		Fingerprint: pluginsdk.TriggerFingerprint(triggerDeliveryFailed, conditionRunFailed, r.SchedulerUUID, r.RunID),
		// Names are written by Lightdash users.
		Detail: strings.TrimSpace(r.SchedulerName + ": " + r.ResourceName),
	}, true
}

// validationEvent returns the event one validation error raises, aimed at the chart or dashboard it names, else the project.
func validationEvent(p orgProject, e validationError, now time.Time) pluginsdk.TriggerEvent {
	target := pluginsdk.TriggerTarget{Kind: kindProject, Name: p.ProjectUUID}
	switch {
	case e.ChartUUID != "":
		target = pluginsdk.TriggerTarget{Kind: kindChart, Name: e.ChartUUID}
	case e.DashboardUUID != "":
		target = pluginsdk.TriggerTarget{Kind: kindDashboard, Name: e.DashboardUUID}
	}
	facts := map[string]any{"condition": conditionInvalid, "project_uuid": p.ProjectUUID}
	setFact(facts, "source", e.Source)
	setFact(facts, "error_type", e.ErrorType)
	setFact(facts, "validation_uuid", e.ValidationUUID)
	setFact(facts, "table_name", e.TableName)
	setFact(facts, "field_name", e.FieldName)
	// The validation UUID changes with each validation run, so the fingerprint uses what the error is about instead.
	return pluginsdk.TriggerEvent{
		Target:      target,
		Facts:       facts,
		ObservedAt:  now,
		Fingerprint: pluginsdk.TriggerFingerprint(triggerValidationError, conditionInvalid, target.Name, e.ErrorType, e.TableName, e.FieldName, e.Error),
		// Names and messages quote content and dbt code users write.
		Detail: strings.TrimSpace(e.Name + ": " + e.Error),
	}
}

// setFact records a string fact when set, cut to the SDK's bound.
func setFact(facts map[string]any, key, value string) {
	if value == "" {
		return
	}
	if len(value) > pluginsdk.MaxTriggerFactLength {
		value = value[:pluginsdk.MaxTriggerFactLength]
	}
	facts[key] = value
}
