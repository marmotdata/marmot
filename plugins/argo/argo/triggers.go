package argo

import (
	"context"
	"fmt"
	"slices"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Triggers poll Argo and report failures as typed events. They only ever read. Which triggers run, and their parameters, comes from the runner's own local policy, never from Marmot.

const (
	triggerWorkflowFailed       = "workflow_failed"
	triggerApplicationUnhealthy = "application_unhealthy"

	conditionFailed    = "failed"
	conditionDegraded  = "degraded"
	conditionOutOfSync = "out_of_sync"

	defaultIntervalMinutes = 5
	maxIntervalMinutes     = 60
	// maxFailedScan bounds the failed workflows read per namespace per poll.
	maxFailedScan = 200
)

var appConditions = []string{conditionDegraded, conditionOutOfSync}

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	interval := pluginsdk.ToolParam{Name: "interval_minutes", Description: "Minutes between polls. Defaults to 5", Type: pluginsdk.ParamInt, Min: 1, Max: maxIntervalMinutes}
	return []pluginsdk.TriggerSpec{
		{
			Name: triggerWorkflowFailed, Version: 1,
			Title:       "Workflow failed",
			Description: "Polls Argo Workflows and fires once for each workflow started from a watched template that ends Failed or Error.",
			Targets:     []pluginsdk.TargetKind{kindWorkflow},
			Conditions:  []string{conditionFailed},
			Params: []pluginsdk.ToolParam{
				{Name: "templates", Description: "Templates to watch, as namespace/name, or the name alone for a cluster workflow template. Defaults to every template", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 320},
				{Name: "namespaces", Description: "Namespaces to watch. Defaults to the configured namespaces, or every namespace", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 63},
				interval,
			},
		},
		{
			Name: triggerApplicationUnhealthy, Version: 1,
			Title:       "Application unhealthy",
			Description: "Polls Argo CD and fires once when an application's health turns Degraded or its sync status turns OutOfSync. It clears when the application recovers, so a later failure fires again.",
			Targets:     []pluginsdk.TargetKind{kindApplication},
			Conditions:  appConditions,
			Params: []pluginsdk.ToolParam{
				{Name: "applications", Description: "Applications to watch, by name. Defaults to every application in the watched projects", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 253},
				{Name: "projects", Description: "Projects to watch. Defaults to the configured projects, or every project", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 253},
				{Name: "conditions", Description: "Conditions to report. Defaults to both", Type: pluginsdk.ParamEnumList, MaxItems: len(appConditions), Enum: appConditions},
				interval,
			},
		},
	}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// poller is one trigger's poll, which emits what newly holds.
type poller interface {
	poll(ctx context.Context, now time.Time, emit func(pluginsdk.TriggerEvent) error) error
}

// Watch polls until ctx ends, emitting an event for each new failure.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return err
	}
	var p poller
	switch trigger {
	case triggerWorkflowFailed:
		c, err := workflowsClient(ctx, config)
		if err != nil {
			return err
		}
		p = newWorkflowWatch(c, config, params)
	case triggerApplicationUnhealthy:
		c, err := argoCDClient(ctx, config)
		if err != nil {
			return err
		}
		p = newAppWatch(c, config, params)
	default:
		return fmt.Errorf("unknown trigger %q", trigger)
	}
	interval := time.Duration(defaultIntervalMinutes) * time.Minute
	if n, ok := params["interval_minutes"].(int64); ok {
		interval = time.Duration(n) * time.Minute
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := p.poll(ctx, time.Now(), emit); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			// A failed poll is retried at the next tick, so a blip in the API does not end the watch.
			log.Warn().Err(err).Str("trigger", trigger).Msg("Polling Argo failed")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func stringList(params map[string]any, key string) []string {
	v, _ := params[key].([]string)
	return v
}

type workflowWatch struct {
	c          *client
	namespaces []string
	templates  []string
	// active holds the fingerprints already reported that are still listed, so each failure is reported once.
	active map[string]bool
}

func newWorkflowWatch(c *client, config *Config, params map[string]any) *workflowWatch {
	w := &workflowWatch{c: c, namespaces: config.Namespaces, templates: stringList(params, "templates"), active: map[string]bool{}}
	if ns := stringList(params, "namespaces"); len(ns) > 0 {
		w.namespaces = ns
	}
	return w
}

func (w *workflowWatch) poll(ctx context.Context, now time.Time, emit func(pluginsdk.TriggerEvent) error) error {
	namespaces := w.namespaces
	if len(namespaces) == 0 {
		namespaces = []string{""}
	}
	holding := map[string]bool{}
	for _, ns := range namespaces {
		wfs, err := w.c.listWorkflows(ctx, ns, labelPhase+" in (Failed,Error)", maxFailedScan)
		if err != nil {
			return fmt.Errorf("listing failed workflows%s: %w", inNamespace(ns), err)
		}
		for _, wf := range wfs {
			ev, ok := w.event(wf, now)
			if !ok {
				continue
			}
			holding[ev.Fingerprint] = true
			if w.active[ev.Fingerprint] {
				continue
			}
			if err := emit(ev); err != nil {
				return fmt.Errorf("emitting an event for workflow %s: %w", wf.Metadata.Name, err)
			}
			w.active[ev.Fingerprint] = true
		}
	}
	for fp := range w.active {
		if !holding[fp] {
			delete(w.active, fp)
		}
	}
	return nil
}

// event is the event a failed workflow raises, when it was started from a watched template.
func (w *workflowWatch) event(wf workflow, now time.Time) (pluginsdk.TriggerEvent, bool) {
	if wf.Status.Phase != "Failed" && wf.Status.Phase != "Error" {
		return pluginsdk.TriggerEvent{}, false
	}
	key, cluster := "", false
	if name := wf.Metadata.Labels[labelWorkflowTemplate]; name != "" {
		key = templateKey(wf.Metadata.Namespace, name, false)
	} else if name := wf.Metadata.Labels[labelClusterWorkflowTemplate]; name != "" {
		key, cluster = name, true
	} else {
		return pluginsdk.TriggerEvent{}, false
	}
	if len(w.templates) > 0 && !slices.Contains(w.templates, key) {
		return pluginsdk.TriggerEvent{}, false
	}
	facts := map[string]any{"condition": conditionFailed, "phase": wf.Status.Phase, "template": key, "cluster_scope": cluster}
	if wf.Status.FinishedAt != "" {
		facts["finished_at"] = wf.Status.FinishedAt
	}
	if cron := wf.Metadata.Labels[labelCronWorkflow]; cron != "" {
		facts["cron_workflow"] = cron
	}
	id := wf.Metadata.UID
	if id == "" {
		id = wf.Metadata.Namespace + "/" + wf.Metadata.Name
	}
	return pluginsdk.TriggerEvent{
		Trigger:     triggerWorkflowFailed,
		Target:      pluginsdk.TriggerTarget{Kind: kindWorkflow, Namespace: wf.Metadata.Namespace, Name: wf.Metadata.Name},
		Facts:       facts,
		ObservedAt:  now,
		Fingerprint: pluginsdk.TriggerFingerprint(triggerWorkflowFailed, id),
		Detail:      wf.Status.Message,
	}, true
}

type appWatch struct {
	c            *client
	projects     []string
	applications []string
	conditions   []string
	active       map[string]bool
}

func newAppWatch(c *client, config *Config, params map[string]any) *appWatch {
	w := &appWatch{c: c, projects: config.Projects, applications: stringList(params, "applications"), conditions: appConditions, active: map[string]bool{}}
	if p := stringList(params, "projects"); len(p) > 0 {
		w.projects = p
	}
	if v := stringList(params, "conditions"); len(v) > 0 {
		w.conditions = v
	}
	return w
}

func (w *appWatch) poll(ctx context.Context, now time.Time, emit func(pluginsdk.TriggerEvent) error) error {
	apps, err := w.c.listApplications(ctx, w.projects)
	if err != nil {
		return fmt.Errorf("listing Argo CD applications: %w", err)
	}
	holding := map[string]bool{}
	for _, a := range apps {
		if len(w.applications) > 0 && !slices.Contains(w.applications, a.Metadata.Name) {
			continue
		}
		for _, ev := range appEvents(a, w.conditions, now) {
			holding[ev.Fingerprint] = true
			if w.active[ev.Fingerprint] {
				continue
			}
			if err := emit(ev); err != nil {
				return fmt.Errorf("emitting an event for application %s: %w", a.Metadata.Name, err)
			}
			w.active[ev.Fingerprint] = true
		}
	}
	for fp := range w.active {
		if !holding[fp] {
			delete(w.active, fp)
		}
	}
	return nil
}

// appEvents returns the events an application's current state raises.
func appEvents(a application, conditions []string, now time.Time) []pluginsdk.TriggerEvent {
	var out []pluginsdk.TriggerEvent
	base := func(condition, detail string) pluginsdk.TriggerEvent {
		facts := map[string]any{
			"condition":   condition,
			"project":     a.Spec.Project,
			"health":      a.Status.Health.Status,
			"sync_status": a.Status.Sync.Status,
			"auto_sync":   a.autoSync(),
		}
		if a.Status.Sync.Revision != "" {
			facts["revision"] = a.Status.Sync.Revision
		}
		return pluginsdk.TriggerEvent{
			Trigger:     triggerApplicationUnhealthy,
			Target:      pluginsdk.TriggerTarget{Kind: kindApplication, Namespace: a.Metadata.Namespace, Name: a.Metadata.Name},
			Facts:       facts,
			ObservedAt:  now,
			Fingerprint: pluginsdk.TriggerFingerprint(triggerApplicationUnhealthy, condition, a.Metadata.Namespace, a.Metadata.Name),
			Detail:      detail,
		}
	}
	if slices.Contains(conditions, conditionDegraded) && a.Status.Health.Status == "Degraded" {
		out = append(out, base(conditionDegraded, a.Status.Health.Message))
	}
	if slices.Contains(conditions, conditionOutOfSync) && a.Status.Sync.Status == "OutOfSync" {
		out = append(out, base(conditionOutOfSync, ""))
	}
	return out
}
