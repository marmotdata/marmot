package looker

import (
	"context"
	"fmt"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Triggers poll Looker and report schedules whose last run failed, as typed events. They only ever read. Which triggers run, and their parameters, comes from the runner's own local policy, never from Marmot.

const (
	triggerScheduleFailing = "schedule_failing"
	conditionRunFailed     = "last_run_failed"

	defaultIntervalMinutes = 10
	maxIntervalMinutes     = 120
)

// failedStatuses are the last_run_status values that mean a schedule's delivery did not go out.
var failedStatuses = []string{"failure", "error"}

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{
		{
			Name:        triggerScheduleFailing,
			Version:     1,
			Title:       "Schedule failing",
			Description: "Polls Looker and fires once per failed run of an enabled schedule. A later failed run fires again; a successful run clears it.",
			Targets:     []pluginsdk.TargetKind{kindScheduledPlan},
			Conditions:  []string{conditionRunFailed},
			Params: []pluginsdk.ToolParam{
				{Name: "interval_minutes", Description: "Minutes between polls. Defaults to 10", Type: pluginsdk.ParamInt, Min: 1, Max: maxIntervalMinutes},
			},
		},
	}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch polls Looker until ctx ends, emitting an event for each new failed run.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerScheduleFailing {
		return fmt.Errorf("unknown trigger %q", trigger)
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return err
	}
	w := newWatch(s.client(ctx, config))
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
			// A failed poll is retried at the next tick, so a blip in Looker's API does not end the watch.
			log.Warn().Err(err).Msg("Polling Looker failed")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

type watch struct {
	c *client
	// active holds the fingerprints already reported that still hold, so each failed run is reported once.
	active map[string]bool
}

func newWatch(c *client) *watch {
	return &watch{c: c, active: map[string]bool{}}
}

// poll reads every schedule once and emits each failed run not yet reported.
func (w *watch) poll(ctx context.Context, now time.Time, emit func(pluginsdk.TriggerEvent) error) error {
	plans, err := w.c.listScheduledPlans(ctx)
	if err != nil {
		return fmt.Errorf("listing Looker schedules: %w", err)
	}
	holding := map[string]bool{}
	for _, sp := range plans {
		ev, ok := failingEvent(sp, now)
		if !ok {
			continue
		}
		holding[ev.Fingerprint] = true
		if w.active[ev.Fingerprint] {
			continue
		}
		if err := emit(ev); err != nil {
			return fmt.Errorf("emitting an event for schedule %s: %w", sp.ID, err)
		}
		w.active[ev.Fingerprint] = true
	}
	// A failure that no longer holds clears, so the schedule can fire again later.
	for fp := range w.active {
		if !holding[fp] {
			delete(w.active, fp)
		}
	}
	return nil
}

// failingEvent returns the event an enabled schedule whose last run failed raises.
func failingEvent(sp scheduledPlan, now time.Time) (pluginsdk.TriggerEvent, bool) {
	if !sp.Enabled || !isFailed(sp.LastRunStatus) {
		return pluginsdk.TriggerEvent{}, false
	}
	facts := map[string]any{
		"condition":       conditionRunFailed,
		"last_run_status": strings.ToLower(sp.LastRunStatus),
	}
	if sp.LastRunAt != "" {
		facts["last_run_at"] = sp.LastRunAt
	}
	switch {
	case sp.LookID != "":
		facts["look_id"] = sp.LookID
	case sp.DashboardID != "":
		facts["dashboard_id"] = sp.DashboardID
	case sp.LookMLDashboardID != "":
		facts["lookml_dashboard_id"] = sp.LookMLDashboardID
	}
	return pluginsdk.TriggerEvent{
		Target:     pluginsdk.TriggerTarget{Kind: kindScheduledPlan, Name: sp.ID},
		Facts:      facts,
		ObservedAt: now,
		// The run time is part of the fingerprint, so each failed run is its own event.
		Fingerprint: pluginsdk.TriggerFingerprint(triggerScheduleFailing, conditionRunFailed, sp.ID, sp.LastRunAt),
		// The schedule's name is written by Looker users.
		Detail: sp.Name,
	}, true
}

func isFailed(status string) bool {
	s := strings.ToLower(strings.TrimSpace(status))
	for _, f := range failedStatuses {
		if s == f {
			return true
		}
	}
	return false
}
