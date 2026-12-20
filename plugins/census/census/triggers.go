package census

import (
	"context"
	"fmt"
	"slices"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Triggers poll Census and report syncs whose last run failed as typed events. They only ever read. Which triggers run, and their parameters, comes from the runner's own local policy, never from Marmot.

const (
	triggerSyncFailing = "sync_failing"
	conditionFailed    = "failed"

	defaultIntervalMinutes = 5
	maxIntervalMinutes     = 60
	// recentRunsRead is how many of a failing sync's newest runs are read to find the failed one.
	recentRunsRead = 5
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{
		{
			Name:        triggerSyncFailing,
			Version:     1,
			Title:       "Sync failing",
			Description: "Polls Census and fires once per failed run while a sync is failing. A later failed run fires again; a successful run clears it.",
			Targets:     []pluginsdk.TargetKind{kindSync},
			Conditions:  []string{conditionFailed},
			Params: []pluginsdk.ToolParam{
				{Name: "syncs", Description: "IDs of the syncs to watch. Defaults to every sync the access token can see", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 18},
				{Name: "interval_minutes", Description: "Minutes between polls. Defaults to 5", Type: pluginsdk.ParamInt, Min: 1, Max: maxIntervalMinutes},
			},
		},
	}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch polls Census until ctx ends, emitting an event for each new failed run.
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
			// A failed poll is retried at the next tick, so a blip in Census's API does not end the watch.
			log.Warn().Err(err).Msg("Polling Census failed")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

type watch struct {
	c        *client
	pageSize int
	syncs    []string
	// active holds, by sync, the fingerprint already reported that still holds, so each failed run is reported once.
	active map[int64]string
}

func newWatch(c *client, pageSize int, params map[string]any) *watch {
	w := &watch{c: c, pageSize: pageSize, active: map[int64]string{}}
	if v, ok := params["syncs"].([]string); ok {
		w.syncs = v
	}
	return w
}

// poll reads every watched sync once and emits what newly failed.
func (w *watch) poll(ctx context.Context, now time.Time, emit func(pluginsdk.TriggerEvent) error) error {
	syncs, err := w.c.listSyncs(ctx, w.pageSize)
	if err != nil {
		return fmt.Errorf("listing Census syncs: %w", err)
	}
	holding := map[int64]string{}
	for i := range syncs {
		s := &syncs[i]
		if len(w.syncs) > 0 && !slices.Contains(w.syncs, id(s.ID)) {
			continue
		}
		if s.Status != "failing" {
			continue
		}
		run, err := w.failedRun(ctx, s.ID)
		if err != nil {
			// The run that failed cannot be named this time, so what was reported for the sync still holds until the next poll.
			log.Debug().Err(err).Int64("sync", s.ID).Msg("Reading the runs of a failing Census sync failed")
			if fp, ok := w.active[s.ID]; ok {
				holding[s.ID] = fp
			}
			continue
		}
		if run == nil {
			// No failed run among the newest: the sync is recovering.
			continue
		}
		// The run's ID is part of the fingerprint, so each failed run after a good one is its own event.
		fp := pluginsdk.TriggerFingerprint(triggerSyncFailing, conditionFailed, id(s.ID), id(run.ID))
		holding[s.ID] = fp
		if w.active[s.ID] == fp {
			continue
		}
		facts := map[string]any{
			"condition": conditionFailed,
			"label":     s.Label,
			"run_id":    id(run.ID),
		}
		if s.ActivationID != "" {
			facts["activation_id"] = s.ActivationID
		}
		if run.CompletedAt != nil && *run.CompletedAt != "" {
			facts["failed_at"] = *run.CompletedAt
		}
		ev := pluginsdk.TriggerEvent{
			Trigger:     triggerSyncFailing,
			Target:      pluginsdk.TriggerTarget{Kind: kindSync, Name: id(s.ID)},
			Facts:       facts,
			ObservedAt:  now,
			Fingerprint: fp,
			Detail:      run.errorText(),
		}
		if err := emit(ev); err != nil {
			return fmt.Errorf("emitting an event for sync %d: %w", s.ID, err)
		}
		holding[s.ID] = fp
	}
	// A failure that no longer holds clears, so the same sync can fire again later.
	w.active = holding
	return nil
}

// failedRun is the newest failed run among a sync's latest runs, or nil when none of them failed.
func (w *watch) failedRun(ctx context.Context, syncID int64) (*syncRun, error) {
	runs, err := w.c.latestRuns(ctx, syncID, recentRunsRead)
	if err != nil {
		return nil, err
	}
	for i := range runs {
		if runs[i].Status == "failed" {
			return &runs[i], nil
		}
	}
	return nil, nil
}
