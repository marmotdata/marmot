package hightouch

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Triggers poll Hightouch and report syncs whose last run went wrong as typed events. They only ever read. Which triggers run, and their parameters, comes from the runner's own local policy, never from Marmot.

const (
	triggerSyncFailing = "sync_failing"

	defaultIntervalMinutes = 5
	maxIntervalMinutes     = 60
)

// failingConditions are the sync statuses the trigger reports: a failed run, a run that finished with rows the destination rejected, and a run that stopped part way.
var failingConditions = []string{"failed", "warning", "interrupted"}

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{
		{
			Name:        triggerSyncFailing,
			Version:     1,
			Title:       "Sync failing",
			Description: "Polls Hightouch and fires once per run when a sync's last run failed, finished with rejected rows or was interrupted. A later bad run fires again; a successful run clears it.",
			Targets:     []pluginsdk.TargetKind{kindSync},
			Conditions:  failingConditions,
			Params: []pluginsdk.ToolParam{
				{Name: "syncs", Description: "IDs of the syncs to watch. Defaults to every sync the API key can see", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 18},
				{Name: "conditions", Description: "Conditions to report. Defaults to all three", Type: pluginsdk.ParamEnumList, MaxItems: len(failingConditions), Enum: failingConditions},
				{Name: "interval_minutes", Description: "Minutes between polls. Defaults to 5", Type: pluginsdk.ParamInt, Min: 1, Max: maxIntervalMinutes},
			},
		},
	}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch polls Hightouch until ctx ends, emitting an event for each new bad run.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerSyncFailing {
		return fmt.Errorf("unknown trigger %q", trigger)
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return err
	}
	w := newWatch(s.client(ctx, config), config.PageSize, params)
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
			// A failed poll is retried at the next tick, so a blip in Hightouch's API does not end the watch.
			log.Warn().Err(err).Msg("Polling Hightouch failed")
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
	syncs      []string
	conditions []string
	// active holds the fingerprints already reported that still hold, so each bad run is reported once.
	active map[string]bool
}

func newWatch(c *client, pageSize int, params map[string]any) *watch {
	w := &watch{c: c, pageSize: pageSize, conditions: failingConditions, active: map[string]bool{}}
	if v, ok := params["syncs"].([]string); ok {
		w.syncs = v
	}
	if v, ok := params["conditions"].([]string); ok && len(v) > 0 {
		w.conditions = v
	}
	return w
}

// poll reads every watched sync once and emits what newly went wrong.
func (w *watch) poll(ctx context.Context, now time.Time, emit func(pluginsdk.TriggerEvent) error) error {
	syncs, err := w.c.listSyncs(ctx, w.pageSize)
	if err != nil {
		return fmt.Errorf("listing Hightouch syncs: %w", err)
	}
	holding := map[string]bool{}
	for i := range syncs {
		s := &syncs[i]
		if len(w.syncs) > 0 && !slices.Contains(w.syncs, id(s.ID)) {
			continue
		}
		if !slices.Contains(w.conditions, s.Status) {
			continue
		}
		// The last run's time is part of the fingerprint, so each bad run after a good one is its own event.
		fp := pluginsdk.TriggerFingerprint(triggerSyncFailing, s.Status, id(s.ID), s.lastRun())
		holding[fp] = true
		if w.active[fp] {
			continue
		}
		facts := map[string]any{
			"condition":      s.Status,
			"slug":           s.Slug,
			"model_id":       id(s.ModelID),
			"destination_id": id(s.DestinationID),
		}
		if s.lastRun() != "" {
			facts["last_run_at"] = s.lastRun()
		}
		ev := pluginsdk.TriggerEvent{
			Trigger:     triggerSyncFailing,
			Target:      pluginsdk.TriggerTarget{Kind: kindSync, Name: id(s.ID)},
			Facts:       facts,
			ObservedAt:  now,
			Fingerprint: fp,
			Detail:      w.lastError(ctx, s),
		}
		if err := emit(ev); err != nil {
			return fmt.Errorf("emitting an event for sync %d: %w", s.ID, err)
		}
		w.active[fp] = true
	}
	// A bad run that no longer holds clears, so the same condition can fire again later.
	for fp := range w.active {
		if !holding[fp] {
			delete(w.active, fp)
		}
	}
	return nil
}

// lastError is the error of the sync's last run, as untrusted detail, or "" when it cannot be read. Missing detail never holds an event back.
func (w *watch) lastError(ctx context.Context, s *sync) string {
	last, err := time.Parse(time.RFC3339Nano, s.lastRun())
	if err != nil {
		return ""
	}
	q := url.Values{"after": {last.Add(-time.Minute).UTC().Format(time.RFC3339)}, "limit": {"10"}, "orderBy": {"id"}}
	runs, _, err := w.c.runsQuery(ctx, s.ID, q)
	if err != nil {
		log.Debug().Err(err).Int64("sync", s.ID).Msg("Reading the last run of a failing Hightouch sync failed")
		return ""
	}
	sortRunsNewestFirst(runs)
	for _, r := range runs {
		if r.Error != nil && *r.Error != "" {
			return clean(*r.Error)
		}
	}
	return ""
}
