package dataform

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

// Triggers poll Dataform and report failed workflow invocations as typed events. They only ever read. Which triggers run, and their parameters, comes from the runner's own local policy, never from Marmot.

const (
	triggerInvocationFailed = "workflow_invocation_failed"

	defaultIntervalMinutes = 5
	maxIntervalMinutes     = 60
	defaultLookbackHours   = 1
	maxLookbackHours       = 72
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{
		{
			Name:        triggerInvocationFailed,
			Version:     1,
			Title:       "Workflow invocation failed",
			Description: "Polls Dataform and fires once for each workflow invocation that ends in failure, naming the first action that failed.",
			Targets:     []pluginsdk.TargetKind{kindWorkflowInvocation},
			Conditions:  []string{"failed"},
			Params: []pluginsdk.ToolParam{
				{Name: "repositories", Description: "Repositories to watch, by ID. Defaults to every repository in the location", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 100, Pattern: idPattern},
				{Name: "workflow_configs", Description: "Only report invocations of these workflow configs, by ID. Defaults to every invocation", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 100, Pattern: idPattern},
				{Name: "interval_minutes", Description: "Minutes between polls. Defaults to 5", Type: pluginsdk.ParamInt, Min: 1, Max: maxIntervalMinutes},
				{Name: "lookback_hours", Description: "Only report invocations that ended this many hours before a poll or later. Defaults to 1", Type: pluginsdk.ParamInt, Min: 1, Max: maxLookbackHours},
			},
		},
	}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch polls Dataform until ctx ends, emitting an event for each newly failed invocation.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerInvocationFailed {
		return fmt.Errorf("unknown trigger %q", trigger)
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return err
	}
	c, err := s.dataform(ctx, config, cloudPlatformReadOnly)
	if err != nil {
		return err
	}
	w := newWatch(c, params)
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
			// A failed poll is retried at the next tick, so a blip in Dataform's API does not end the watch.
			log.Warn().Err(err).Msg("Polling Dataform failed")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

type watch struct {
	c            *dataformClient
	repositories []string
	workflows    []string
	lookback     time.Duration
	// reported holds the invocations already reported that are still inside the lookback window, so each is reported once.
	reported map[string]bool
}

func newWatch(c *dataformClient, params map[string]any) *watch {
	w := &watch{c: c, lookback: defaultLookbackHours * time.Hour, reported: map[string]bool{}}
	if v, ok := params["repositories"].([]string); ok {
		w.repositories = v
	}
	if v, ok := params["workflow_configs"].([]string); ok {
		w.workflows = v
	}
	if n, ok := params["lookback_hours"].(int64); ok {
		w.lookback = time.Duration(n) * time.Hour
	}
	return w
}

// poll reads the invocations of every watched repository once and emits each failure not yet reported.
func (w *watch) poll(ctx context.Context, now time.Time, emit func(pluginsdk.TriggerEvent) error) error {
	repos, err := w.c.listRepositories(ctx)
	if err != nil {
		return fmt.Errorf("listing Dataform repositories: %w", err)
	}
	sort.Slice(repos, func(i, j int) bool { return repos[i].Name < repos[j].Name })
	inWindow := map[string]bool{}
	since := now.Add(-w.lookback)
	for _, repo := range repos {
		repoID := lastSegment(repo.Name)
		if len(w.repositories) > 0 && !slices.Contains(w.repositories, repoID) {
			continue
		}
		invs, err := w.c.listInvocations(ctx, repo.Name)
		if err != nil {
			return fmt.Errorf("listing the invocations of repository %s: %w", repoID, err)
		}
		sort.Slice(invs, func(i, j int) bool { return invs[i].Name < invs[j].Name })
		for _, inv := range invs {
			if inv.State != "FAILED" {
				continue
			}
			wcID := lastSegment(inv.WorkflowConfig)
			if len(w.workflows) > 0 && !slices.Contains(w.workflows, wcID) {
				continue
			}
			ended, err := time.Parse(time.RFC3339Nano, inv.endTime())
			if err != nil || ended.Before(since) {
				continue
			}
			inWindow[inv.Name] = true
			if w.reported[inv.Name] {
				continue
			}
			ev := failedEvent(repoID, inv, now)
			ev.Detail = w.firstFailure(ctx, inv.Name)
			if err := emit(ev); err != nil {
				return fmt.Errorf("emitting an event for invocation %s: %w", inv.Name, err)
			}
			w.reported[inv.Name] = true
		}
	}
	for name := range w.reported {
		if !inWindow[name] {
			delete(w.reported, name)
		}
	}
	return nil
}

func failedEvent(repoID string, inv workflowInvocation, now time.Time) pluginsdk.TriggerEvent {
	facts := map[string]any{"condition": "failed", "repository": repoID, "state": inv.State}
	if wc := lastSegment(inv.WorkflowConfig); wc != "" {
		facts["workflow_config"] = wc
	}
	if t := inv.startTime(); t != "" {
		facts["start_time"] = t
	}
	if t := inv.endTime(); t != "" {
		facts["end_time"] = t
	}
	return pluginsdk.TriggerEvent{
		Trigger:     triggerInvocationFailed,
		Target:      pluginsdk.TriggerTarget{Kind: kindWorkflowInvocation, Namespace: repoID, Name: lastSegment(inv.Name)},
		Facts:       facts,
		ObservedAt:  now,
		Fingerprint: pluginsdk.TriggerFingerprint(triggerInvocationFailed, inv.Name),
	}
}

// firstFailure is the first failed action of an invocation with Dataform's reason, as untrusted detail. A failed read leaves it empty rather than hold the event back.
func (w *watch) firstFailure(ctx context.Context, name string) string {
	actions, _, err := w.c.invocationActions(ctx, name)
	if err != nil {
		log.Debug().Err(err).Str("invocation", name).Msg("Reading the actions of a failed invocation failed")
		return ""
	}
	for _, a := range actions {
		if a.State == "FAILED" {
			detail := a.Target.String() + ": " + a.FailureReason
			if len(detail) > pluginsdk.MaxTriggerDetail {
				detail = strings.ToValidUTF8(detail[:pluginsdk.MaxTriggerDetail], "")
			}
			return detail
		}
	}
	return ""
}
