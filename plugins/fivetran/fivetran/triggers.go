package fivetran

import (
	"context"
	"fmt"
	"slices"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Triggers poll Fivetran and report connections that fail as typed events. They only ever read. Which triggers run, and their parameters, comes from the runner's own local policy, never from Marmot.

const (
	triggerConnectionFailing = "connection_failing"

	conditionSyncFailed  = "sync_failed"
	conditionSetupBroken = "setup_broken"

	defaultIntervalMinutes = 5
	maxIntervalMinutes     = 60
)

var failingConditions = []string{conditionSyncFailed, conditionSetupBroken}

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{
		{
			Name:        triggerConnectionFailing,
			Version:     1,
			Title:       "Connection failing",
			Description: "Polls Fivetran and fires once per failure when a connection's last sync failed, or once when its setup breaks. A later failed sync fires again; a successful sync or a repaired setup clears it.",
			Targets:     []pluginsdk.TargetKind{kindConnection},
			Conditions:  failingConditions,
			Params: []pluginsdk.ToolParam{
				{Name: "destinations", Description: "Destinations to watch, by name or ID. Defaults to every destination the API key can see", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 256},
				{Name: "conditions", Description: "Conditions to report. Defaults to both", Type: pluginsdk.ParamEnumList, MaxItems: len(failingConditions), Enum: failingConditions},
				{Name: "interval_minutes", Description: "Minutes between polls. Defaults to 5", Type: pluginsdk.ParamInt, Min: 1, Max: maxIntervalMinutes},
			},
		},
	}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch polls Fivetran until ctx ends, emitting an event for each new failure.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerConnectionFailing {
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
			// A failed poll is retried at the next tick, so a blip in Fivetran's API does not end the watch.
			log.Warn().Err(err).Msg("Polling Fivetran failed")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

type watch struct {
	c            *client
	pageSize     int
	destinations []string
	conditions   []string
	// active holds the fingerprints already reported that still hold, so each failure is reported once.
	active map[string]bool
}

func newWatch(c *client, pageSize int, params map[string]any) *watch {
	w := &watch{c: c, pageSize: pageSize, conditions: failingConditions, active: map[string]bool{}}
	if v, ok := params["destinations"].([]string); ok {
		w.destinations = v
	}
	if v, ok := params["conditions"].([]string); ok && len(v) > 0 {
		w.conditions = v
	}
	return w
}

// poll reads every watched connection once and emits what newly fails.
func (w *watch) poll(ctx context.Context, now time.Time, emit func(pluginsdk.TriggerEvent) error) error {
	groups, err := w.c.listGroups(ctx, w.pageSize)
	if err != nil {
		return fmt.Errorf("listing Fivetran destinations: %w", err)
	}
	holding := map[string]bool{}
	for _, g := range groups {
		if len(w.destinations) > 0 && !slices.ContainsFunc(w.destinations, func(want string) bool { return matches(want, g.ID, g.Name) }) {
			continue
		}
		conns, err := w.c.listConnections(ctx, g.ID, w.pageSize)
		if err != nil {
			return fmt.Errorf("listing connections of Fivetran destination %s: %w", g.Name, err)
		}
		for _, conn := range conns {
			for _, ev := range failingEvents(conn, w.conditions, now) {
				holding[ev.Fingerprint] = true
				if w.active[ev.Fingerprint] {
					continue
				}
				if err := emit(ev); err != nil {
					return fmt.Errorf("emitting an event for connection %s: %w", conn.ID, err)
				}
				w.active[ev.Fingerprint] = true
			}
		}
	}
	// A failure that no longer holds clears, so the same condition can fire again later.
	for fp := range w.active {
		if !holding[fp] {
			delete(w.active, fp)
		}
	}
	return nil
}

// failingEvents returns the events a connection's current state raises.
func failingEvents(conn connection, conditions []string, now time.Time) []pluginsdk.TriggerEvent {
	var out []pluginsdk.TriggerEvent
	base := func(condition string, fingerprintParts ...string) pluginsdk.TriggerEvent {
		facts := map[string]any{
			"condition": condition,
			"service":   conn.Service,
			"schema":    conn.Schema,
			"paused":    conn.Paused,
		}
		if conn.FailedAt != "" {
			facts["failed_at"] = conn.FailedAt
		}
		if conn.SucceededAt != "" {
			facts["succeeded_at"] = conn.SucceededAt
		}
		return pluginsdk.TriggerEvent{
			Trigger:     triggerConnectionFailing,
			Target:      pluginsdk.TriggerTarget{Kind: kindConnection, Namespace: conn.GroupID, Name: conn.ID},
			Facts:       facts,
			ObservedAt:  now,
			Fingerprint: pluginsdk.TriggerFingerprint(append([]string{triggerConnectionFailing, condition, conn.ID}, fingerprintParts...)...),
			Detail:      firstMessage(conn.Status),
		}
	}
	if slices.Contains(conditions, conditionSyncFailed) && lastSyncFailed(conn) {
		// The failure time is part of the fingerprint, so each failed sync after a success is its own event.
		out = append(out, base(conditionSyncFailed, conn.FailedAt))
	}
	if slices.Contains(conditions, conditionSetupBroken) && conn.Status.SetupState == "broken" {
		out = append(out, base(conditionSetupBroken))
	}
	return out
}

// lastSyncFailed reports whether a connection's most recent sync ended in failure.
func lastSyncFailed(conn connection) bool {
	failed, err := time.Parse(time.RFC3339Nano, conn.FailedAt)
	if err != nil {
		return false
	}
	succeeded, err := time.Parse(time.RFC3339Nano, conn.SucceededAt)
	if err != nil {
		return true
	}
	return failed.After(succeeded)
}

// firstMessage is the first task or warning Fivetran shows on a connection, as untrusted detail.
func firstMessage(st connectionStatus) string {
	for _, m := range append(append([]statusMessage{}, st.Tasks...), st.Warnings...) {
		if m.Message != "" {
			return m.Code + ": " + m.Message
		}
	}
	return ""
}
