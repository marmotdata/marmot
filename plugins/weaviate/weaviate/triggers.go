package weaviate

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Triggers poll Weaviate and report shards and nodes that go wrong as typed events. They only ever read. Which triggers run, and their parameters, comes from the runner's own local policy, never from Marmot.

const (
	triggerClusterUnhealthy = "cluster_unhealthy"

	conditionShardReadOnly = "shard_readonly"
	conditionNodeUnhealthy = "node_unhealthy"

	defaultIntervalMinutes = 5
	maxIntervalMinutes     = 60
)

var unhealthyConditions = []string{conditionShardReadOnly, conditionNodeUnhealthy}

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{
		{
			Name:        triggerClusterUnhealthy,
			Version:     1,
			Title:       "Shard read-only or node unhealthy",
			Description: "Polls Weaviate and fires once when a shard becomes READONLY, as Weaviate does when a disk fills, or when a node stops reporting HEALTHY. It clears when the shard is READY or the node HEALTHY again, so a later change fires again; a COLD tenant's shard never fires.",
			Targets:     []pluginsdk.TargetKind{kindShard, kindNode},
			Conditions:  unhealthyConditions,
			Params: []pluginsdk.ToolParam{
				{Name: "collections", Description: "Collections whose shards to watch. Defaults to every collection", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 256},
				{Name: "conditions", Description: "Conditions to report. Defaults to both", Type: pluginsdk.ParamEnumList, MaxItems: len(unhealthyConditions), Enum: unhealthyConditions},
				{Name: "interval_minutes", Description: "Minutes between polls. Defaults to 5", Type: pluginsdk.ParamInt, Min: 1, Max: maxIntervalMinutes},
			},
		},
	}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch polls Weaviate until ctx ends, emitting an event for each new problem.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerClusterUnhealthy {
		return fmt.Errorf("unknown trigger %q", trigger)
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return err
	}
	w := newWatch(newConfigClient(ctx, config), params)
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
			// A failed poll is retried at the next tick, so a blip does not end the watch.
			log.Warn().Err(err).Msg("Polling Weaviate failed")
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
	// active holds the fingerprints already reported that still hold, so each problem is reported once.
	active map[string]bool
}

func newWatch(c *client, params map[string]any) *watch {
	w := &watch{c: c, conditions: unhealthyConditions, active: map[string]bool{}}
	if v, ok := params["collections"].([]string); ok {
		w.collections = v
	}
	if v, ok := params["conditions"].([]string); ok && len(v) > 0 {
		w.conditions = v
	}
	return w
}

func (w *watch) watches(className string) bool {
	return len(w.collections) == 0 || slices.ContainsFunc(w.collections, func(n string) bool { return strings.EqualFold(n, className) })
}

// poll reads the nodes and watched shards once and emits what has newly gone wrong. A poll that fails part way changes nothing, so a problem it did not get to see is not cleared.
func (w *watch) poll(ctx context.Context, now time.Time, emit func(pluginsdk.TriggerEvent) error) error {
	var events []pluginsdk.TriggerEvent
	if slices.Contains(w.conditions, conditionNodeUnhealthy) {
		nodes, err := w.c.nodes(ctx, "")
		if err != nil {
			return fmt.Errorf("reading Weaviate's nodes: %w", err)
		}
		for _, n := range nodes {
			if n.Status == "HEALTHY" {
				continue
			}
			events = append(events, pluginsdk.TriggerEvent{
				Trigger:     triggerClusterUnhealthy,
				Target:      pluginsdk.TriggerTarget{Kind: kindNode, Name: n.Name},
				Facts:       map[string]any{"condition": conditionNodeUnhealthy, "status": n.Status, "version": n.Version, "operational_mode": n.OperationalMode},
				ObservedAt:  now,
				Fingerprint: pluginsdk.TriggerFingerprint(triggerClusterUnhealthy, conditionNodeUnhealthy, n.Name, n.Status),
			})
		}
	}
	if slices.Contains(w.conditions, conditionShardReadOnly) {
		classes, err := w.c.schema(ctx)
		if err != nil {
			return fmt.Errorf("reading the Weaviate schema: %w", err)
		}
		for _, cl := range classes {
			if !w.watches(cl.Class) {
				continue
			}
			shards, err := w.c.shards(ctx, cl.Class)
			if err != nil {
				return fmt.Errorf("reading the shards of %s: %w", cl.Class, err)
			}
			for _, s := range shards {
				if s.Status != "READONLY" {
					continue
				}
				events = append(events, pluginsdk.TriggerEvent{
					Trigger:     triggerClusterUnhealthy,
					Target:      pluginsdk.TriggerTarget{Kind: kindShard, Namespace: cl.Class, Name: s.Name},
					Facts:       map[string]any{"condition": conditionShardReadOnly, "collection": cl.Class, "shard": s.Name, "status": s.Status, "multi_tenancy": cl.multiTenant()},
					ObservedAt:  now,
					Fingerprint: pluginsdk.TriggerFingerprint(triggerClusterUnhealthy, conditionShardReadOnly, cl.Class, s.Name),
				})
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
	// A problem that no longer holds clears, so the same one can fire again later.
	for fp := range w.active {
		if !holding[fp] {
			delete(w.active, fp)
		}
	}
	return nil
}
