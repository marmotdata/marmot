package kestra

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Triggers poll Kestra and report executions that end badly as typed events. They only ever read. Which triggers run, and their parameters, comes from the runner's own local policy, never from Marmot.

const (
	triggerExecutionFailed = "execution_failed"

	conditionFailed = "failed"
	conditionKilled = "killed"
	conditionWarned = "warning"

	defaultIntervalMinutes = 5
	maxIntervalMinutes     = 60
	// pollSize is how many of the newest matching executions one poll reads.
	pollSize = 100
	// seenFor is how long a reported execution is remembered, so a slow poll never reports it twice.
	seenFor = 24 * time.Hour
)

var executionConditions = []string{conditionFailed, conditionKilled, conditionWarned}

var conditionStates = map[string]string{conditionFailed: "FAILED", conditionKilled: "KILLED", conditionWarned: "WARNING"}

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{
		{
			Name:        triggerExecutionFailed,
			Version:     1,
			Title:       "Execution failed",
			Description: "Polls Kestra and fires once for each execution of a watched flow that ends failed, or killed or with warnings when asked. An execution that is restarted and fails again fires again. Executions that ended before the watch started are not reported.",
			Targets:     []pluginsdk.TargetKind{kindExecution},
			Conditions:  executionConditions,
			Params: []pluginsdk.ToolParam{
				{Name: "namespaces", Description: "Namespaces to watch, with the namespaces below them. Defaults to every namespace", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 150},
				{Name: "flows", Description: "Flows to watch, as namespace/flow_id. Defaults to every flow in the watched namespaces", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 256},
				{Name: "conditions", Description: "Conditions to report. Defaults to failed", Type: pluginsdk.ParamEnumList, MaxItems: len(executionConditions), Enum: executionConditions},
				{Name: "interval_minutes", Description: "Minutes between polls. Defaults to 5", Type: pluginsdk.ParamInt, Min: 1, Max: maxIntervalMinutes},
			},
		},
	}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch polls Kestra until ctx ends, emitting an event for each execution that newly ends badly.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerExecutionFailed {
		return fmt.Errorf("unknown trigger %q", trigger)
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return err
	}
	w := newWatch(s.client(ctx, config), params, time.Now())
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
			// A failed poll is retried at the next tick, so a blip in Kestra's API does not end the watch.
			log.Warn().Err(err).Msg("Polling Kestra failed")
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
	namespaces []string
	flows      []string
	states     []string
	// since is when the watch started: executions that ended earlier are history, not news.
	since time.Time
	// seen holds the fingerprints already reported and when, so each ending is reported once.
	seen map[string]time.Time
}

func newWatch(c *client, params map[string]any, now time.Time) *watch {
	w := &watch{c: c, since: now, seen: map[string]time.Time{}}
	if v, ok := params["namespaces"].([]string); ok {
		w.namespaces = v
	}
	if v, ok := params["flows"].([]string); ok {
		w.flows = v
	}
	conditions := []string{conditionFailed}
	if v, ok := params["conditions"].([]string); ok && len(v) > 0 {
		conditions = v
	}
	for _, cond := range conditions {
		w.states = append(w.states, conditionStates[cond])
	}
	return w
}

// poll reads the newest matching executions once and emits those that newly ended.
func (w *watch) poll(ctx context.Context, now time.Time, emit func(pluginsdk.TriggerEvent) error) error {
	filter := executionFilter{States: w.states}
	if len(w.namespaces) == 1 {
		filter.NamespacePrefix = w.namespaces[0]
	}
	execs, err := w.c.searchExecutions(ctx, filter, pollSize)
	if err != nil {
		return fmt.Errorf("listing Kestra executions: %w", err)
	}
	for _, e := range execs {
		if !slices.Contains(w.states, e.State.Current) || !inNamespaces(e.Namespace, w.namespaces) {
			continue
		}
		if len(w.flows) > 0 && !slices.Contains(w.flows, e.Namespace+"/"+e.FlowID) {
			continue
		}
		ended, err := time.Parse(time.RFC3339Nano, e.State.EndDate)
		if err != nil || ended.Before(w.since) {
			continue
		}
		ev := executionEvent(e, now)
		if _, done := w.seen[ev.Fingerprint]; done {
			continue
		}
		if err := emit(ev); err != nil {
			return fmt.Errorf("emitting an event for execution %s: %w", e.ID, err)
		}
		w.seen[ev.Fingerprint] = now
	}
	for fp, at := range w.seen {
		if now.Sub(at) > seenFor {
			delete(w.seen, fp)
		}
	}
	return nil
}

// executionEvent describes one execution that ended badly. The end time is part of the fingerprint, so a restarted execution that fails again is its own event.
func executionEvent(e execution, now time.Time) pluginsdk.TriggerEvent {
	condition := conditionFailed
	for c, s := range conditionStates {
		if s == e.State.Current {
			condition = c
		}
	}
	facts := map[string]any{
		"condition":     condition,
		"state":         e.State.Current,
		"flow_id":       e.FlowID,
		"flow_revision": int64(e.FlowRevision),
		"start_date":    e.State.StartDate,
		"end_date":      e.State.EndDate,
	}
	if e.State.Duration != "" {
		facts["duration"] = e.State.Duration
	}
	if restarts := countState(e.State.Histories, "RESTARTED"); restarts > 0 {
		facts["restarts"] = int64(restarts)
	}
	return pluginsdk.TriggerEvent{
		Trigger:     triggerExecutionFailed,
		Target:      pluginsdk.TriggerTarget{Kind: kindExecution, Namespace: e.Namespace, Name: e.ID},
		Facts:       facts,
		ObservedAt:  now,
		Fingerprint: pluginsdk.TriggerFingerprint(triggerExecutionFailed, e.ID, strings.ToLower(e.State.Current), e.State.EndDate),
	}
}

func countState(h []stateHistory, state string) int {
	n := 0
	for _, s := range h {
		if s.State == state {
			n++
		}
	}
	return n
}
