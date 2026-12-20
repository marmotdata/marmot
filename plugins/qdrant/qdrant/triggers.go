package qdrant

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Triggers poll Qdrant and report collections turning unhealthy as typed events. They only ever read. Which triggers run, and their parameters, comes from the runner's own local policy, never from Marmot.

const (
	triggerCollectionUnhealthy = "collection_unhealthy"

	conditionStatusRed      = "status_red"
	conditionStatusYellow   = "status_yellow"
	conditionOptimizerError = "optimizer_error"

	defaultIntervalMinutes = 5
	maxIntervalMinutes     = 60
)

var unhealthyConditions = []string{conditionStatusRed, conditionStatusYellow, conditionOptimizerError}

// defaultConditions leaves out yellow, which a healthy collection shows while it optimises after writes.
var defaultConditions = []string{conditionStatusRed, conditionOptimizerError}

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{
		{
			Name:        triggerCollectionUnhealthy,
			Version:     1,
			Title:       "Collection unhealthy",
			Description: "Polls Qdrant and fires once when a watched collection's status turns red or yellow, or its optimizer reports an error. The event clears when the condition does, so it can fire again later.",
			Targets:     []pluginsdk.TargetKind{kindCollection},
			Conditions:  unhealthyConditions,
			Params: []pluginsdk.ToolParam{
				{Name: "collections", Description: "Collections to watch. Defaults to every collection", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: maxNameLength},
				{Name: "conditions", Description: "Conditions to report. Defaults to status_red and optimizer_error; status_yellow also fires while a collection optimises after writes", Type: pluginsdk.ParamEnumList, MaxItems: len(unhealthyConditions), Enum: unhealthyConditions},
				{Name: "interval_minutes", Description: "Minutes between polls. Defaults to 5", Type: pluginsdk.ParamInt, Min: 1, Max: maxIntervalMinutes},
			},
		},
	}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch polls Qdrant until ctx ends, emitting an event for each collection that turns unhealthy.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerCollectionUnhealthy {
		return fmt.Errorf("unknown trigger %q", trigger)
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return err
	}
	w := newWatch(newSourceClient(ctx, config), params)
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
			// A failed poll is retried at the next tick, so a blip in Qdrant does not end the watch.
			log.Warn().Err(err).Msg("Polling Qdrant failed")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

type watch struct {
	c           *client
	collections []string
	conditions  []string
	// active holds the fingerprints already reported that still hold, so each condition fires once per occurrence.
	active map[string]bool
}

func newWatch(c *client, params map[string]any) *watch {
	w := &watch{c: c, conditions: defaultConditions, active: map[string]bool{}}
	if v, ok := params["collections"].([]string); ok {
		w.collections = v
	}
	if v, ok := params["conditions"].([]string); ok && len(v) > 0 {
		w.conditions = v
	}
	return w
}

// poll reads every watched collection once and emits what has newly turned unhealthy.
func (w *watch) poll(ctx context.Context, now time.Time, emit func(pluginsdk.TriggerEvent) error) error {
	names := w.collections
	if len(names) == 0 {
		var err error
		if names, err = w.c.listCollections(ctx); err != nil {
			return fmt.Errorf("listing Qdrant collections: %w", err)
		}
	}
	names = slices.Clone(names)
	sort.Strings(names)

	holding := map[string]bool{}
	var firstErr error
	for _, name := range names {
		info, err := w.c.getCollection(ctx, name)
		if err != nil {
			if isNotFound(err) {
				continue
			}
			// A collection that cannot be read keeps its active conditions, so it does not fire again when it can.
			for fp := range w.active {
				holding[fp] = true
			}
			if firstErr == nil {
				firstErr = fmt.Errorf("reading Qdrant collection %s: %w", name, err)
			}
			continue
		}
		for _, ev := range unhealthyEvents(name, info, w.conditions, now) {
			holding[ev.Fingerprint] = true
			if w.active[ev.Fingerprint] {
				continue
			}
			if err := emit(ev); err != nil {
				return fmt.Errorf("emitting an event for collection %s: %w", name, err)
			}
			w.active[ev.Fingerprint] = true
		}
	}
	// A condition that no longer holds clears, so it can fire again later.
	for fp := range w.active {
		if !holding[fp] {
			delete(w.active, fp)
		}
	}
	return firstErr
}

// unhealthyEvents returns the events a collection's current state raises.
func unhealthyEvents(name string, info *collectionInfo, conditions []string, now time.Time) []pluginsdk.TriggerEvent {
	optimizerOK, optimizerMessage := optimizerStatus(info.OptimizerStatus)
	event := func(condition, detail string) pluginsdk.TriggerEvent {
		facts := map[string]any{"condition": condition, "status": info.Status, "optimizer_ok": optimizerOK}
		if info.PointsCount != nil {
			facts["points_count"] = *info.PointsCount
		}
		return pluginsdk.TriggerEvent{
			Trigger:     triggerCollectionUnhealthy,
			Target:      pluginsdk.TriggerTarget{Kind: kindCollection, Name: name},
			Facts:       facts,
			ObservedAt:  now,
			Fingerprint: pluginsdk.TriggerFingerprint(triggerCollectionUnhealthy, condition, name),
			Detail:      detail,
		}
	}
	var out []pluginsdk.TriggerEvent
	if info.Status == "red" && slices.Contains(conditions, conditionStatusRed) {
		out = append(out, event(conditionStatusRed, ""))
	}
	if info.Status == "yellow" && slices.Contains(conditions, conditionStatusYellow) {
		out = append(out, event(conditionStatusYellow, ""))
	}
	if !optimizerOK && slices.Contains(conditions, conditionOptimizerError) {
		out = append(out, event(conditionOptimizerError, optimizerMessage))
	}
	return out
}
