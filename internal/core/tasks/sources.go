package tasks

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/pluginserve"
)

// Where a task's events can come from, read in one go for the picker, and the check made when a task is saved that its sources and events exist. What a runner reports is informative: the runner runs only the triggers its own policy names, so only those are offered, and the rest are listed as not allowed rather than hidden. One that is only switched off is offered and says so.

// EventSourceList is every place events can come from on this instance.
type EventSourceList struct {
	Sources []EventSource `json:"sources"`
} // @name TaskEventSources

// EventSource is one kind of source: the catalogue, pipelines, one plugin across every runner source that serves it, or one alerting system across its alert sources.
type EventSource struct {
	Kind string `json:"kind"`
	// Plugin is the plugin or the alerting system.
	Plugin string `json:"plugin,omitempty"`
	// Instances are the plugin's runner sources, or the alerting system's connected sources Marmot reads its alerts from and its alert sources. An alerting system with none is not set up yet.
	Instances []EventSourceInstance `json:"instances"`
	// Ready is whether a task can listen to it now: it has an instance.
	Ready bool `json:"ready"`
	// Connect is the plugin whose source, once connected with its alert tools on, makes an alerting system ready with nothing else set up. Empty for a system only an alert source can send.
	Connect string      `json:"connect,omitempty"`
	Events  []EventSpec `json:"events"`
	// Pipelines are the pipeline names a pipelines trigger can narrow to, for callers who may see ingestion.
	Pipelines []string `json:"pipelines,omitempty"`
	// SameProblem says what makes two events the same problem for the repeat control.
	SameProblem string `json:"same_problem"`
} // @name TaskEventSource

// EventSourceInstance is one runner source or alert source.
type EventSourceInstance struct {
	Name string `json:"name"`
	// Connected is whether a runner serving it is connected now. Always true for an alert source, which needs no connection.
	Connected bool `json:"connected"`
	// Namespaces are the namespaces the runner's policy watches, when it lists them.
	Namespaces []string `json:"namespaces,omitempty"`
	// Via is how an alerting system's alerts arrive: source, read from a connected source, or webhook, sent to an alert source.
	Via string `json:"via,omitempty"`
	// Off are the plugin's triggers that are switched off for this pipeline. A task may still listen for them, and waits until someone switches them on.
	Off []string `json:"off,omitempty"`
} // @name TaskEventSourceInstance

// How an alerting system's alerts arrive.
const (
	ViaSource  = "source"
	ViaWebhook = "webhook"
)

// EventSpec is one event a source sends.
type EventSpec struct {
	// Name is what a trigger lists: an event, or a plugin's trigger.
	Name        string `json:"name"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	// Conditions are a plugin trigger's conditions, each of which a task may choose alone as trigger/condition.
	Conditions []EventCondition `json:"conditions,omitempty"`
	Targets    []string         `json:"targets,omitempty"`
	// Allowed is false when no runner's policy runs the trigger. One that is switched off everywhere counts as allowed, since no policy has been asked.
	Allowed bool `json:"allowed"`
	// SwitchedOn is false for a plugin's trigger that is switched off for every pipeline that has it. A task may still name it, and waits until someone switches it on.
	SwitchedOn bool `json:"switched_on"`
} // @name TaskEventSpec

// EventCondition is one condition of a plugin trigger.
type EventCondition struct {
	Name string `json:"name"`
	// Allowed is false when every runner's policy leaves it out.
	Allowed bool `json:"allowed"`
} // @name TaskEventCondition

type runnerSource struct {
	name   string
	plugin string
}

// servedSources lists the sources that may have triggers: those a runner outside Marmot serves, and the pipelines of plugins here that have some, which Marmot's own runner serves or could. Whether it could is for offered to say.
func (s *store) servedSources(ctx context.Context) ([]runnerSource, error) {
	rows, err := s.db.Query(ctx, `
		SELECT name, plugin_id FROM ingestion_schedules WHERE served_by_id IS NOT NULL OR plugin_id = ANY($1) ORDER BY name LIMIT 500`, pluginsWith(SwitchTrigger))
	if err != nil {
		return nil, fmt.Errorf("listing served sources: %w", err)
	}
	defer rows.Close()
	var out []runnerSource
	for rows.Next() {
		var src runnerSource
		if err := rows.Scan(&src.name, &src.plugin); err != nil {
			return nil, err
		}
		out = append(out, src)
	}
	return out, rows.Err()
}

func (s *store) pipelineNames(ctx context.Context) ([]string, error) {
	rows, err := s.db.Query(ctx, `SELECT name FROM ingestion_schedules ORDER BY name LIMIT 500`)
	if err != nil {
		return nil, fmt.Errorf("listing pipelines: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// ListEventSources returns where events can come from. withPipelines adds pipeline names, for a caller who may see ingestion.
func (s *Service) ListEventSources(ctx context.Context, withPipelines bool) (*EventSourceList, error) {
	out := &EventSourceList{Sources: []EventSource{}}
	cat := EventSource{Kind: SourceCatalogue, Instances: []EventSourceInstance{}, SameProblem: SameProblem(SourceCatalogue)}
	for _, e := range CatalogueEvents {
		cat.Events = append(cat.Events, EventSpec{Name: e, Allowed: true, SwitchedOn: true})
	}
	pipes := EventSource{Kind: SourcePipelines, Instances: []EventSourceInstance{}, SameProblem: SameProblem(SourcePipelines),
		Events: []EventSpec{{Name: EventIngestionFinished, Allowed: true, SwitchedOn: true}}}
	if withPipelines {
		names, err := s.store.pipelineNames(ctx)
		if err != nil {
			return nil, err
		}
		pipes.Pipelines = names
	}
	out.Sources = append(out.Sources, cat, pipes)

	if s.triggers != nil {
		plugins, err := s.pluginSources(ctx)
		if err != nil {
			return nil, err
		}
		out.Sources = append(out.Sources, plugins...)
	}

	alerts, err := s.ListAlertSources(ctx, false)
	if err != nil {
		return nil, err
	}
	for _, provider := range AlertProviders {
		src := EventSource{Kind: SourceAlert, Plugin: provider, Instances: []EventSourceInstance{}, SameProblem: SameProblem(SourceAlert)}
		if provider == ProviderGeneric {
			src.SameProblem = "a request with the same Idempotency-Key, or with the same body when it has none, to the same webhook"
		}
		if _, ok := watchTools[provider]; ok {
			src.Connect = provider
		}
		watched, err := s.watchableSources(ctx, provider)
		// One nobody could look up is left out of what is offered, and the rest is offered all the same
		if err != nil && !errors.Is(err, errReportUnknown) {
			return nil, err
		}
		for _, w := range watched {
			src.Instances = append(src.Instances, EventSourceInstance{Name: w.name, Connected: true, Via: ViaSource})
		}
		for _, a := range alerts {
			if a.Provider == provider {
				src.Instances = append(src.Instances, EventSourceInstance{Name: a.Name, Connected: true, Via: ViaWebhook})
			}
		}
		src.Ready = len(src.Instances) > 0
		for _, e := range eventsFrom(provider) {
			spec := EventSpec{Name: e, Allowed: true, SwitchedOn: true}
			if e == EventWebhookReceived {
				spec.Title, spec.Description = "Webhook received", "A signed request was sent to one of these webhooks."
			}
			src.Events = append(src.Events, spec)
		}
		out.Sources = append(out.Sources, src)
	}
	return out, nil
}

// pluginSources groups the sources that have triggers by plugin, merging what each has.
func (s *Service) pluginSources(ctx context.Context) ([]EventSource, error) {
	served, err := s.store.servedSources(ctx)
	if err != nil {
		return nil, err
	}
	byPlugin := map[string]*EventSource{}
	var order []string
	for _, src := range served {
		o, err := s.offered(ctx, src.name)
		if errors.Is(err, ErrSourceNotServed) {
			continue
		}
		if err != nil {
			return nil, err
		}
		report := o.served
		if len(report.Triggers) == 0 {
			continue
		}
		es, ok := byPlugin[src.plugin]
		if !ok {
			es = &EventSource{Kind: SourcePlugin, Plugin: src.plugin, Instances: []EventSourceInstance{}, Events: []EventSpec{}, SameProblem: SameProblem(SourcePlugin)}
			byPlugin[src.plugin] = es
			order = append(order, src.plugin)
		}
		inst := EventSourceInstance{Name: src.name, Connected: o.connected}
		for _, spec := range report.Triggers {
			policy := policyTrigger(report, spec.Name)
			for _, ns := range stringsParam(policy, "namespaces") {
				if !slices.Contains(inst.Namespaces, ns) {
					inst.Namespaces = append(inst.Namespaces, ns)
				}
			}
			mergeTrigger(es, spec, policy)
			if !o.on(SwitchTrigger, spec.Name) {
				inst.Off = append(inst.Off, spec.Name)
				continue
			}
			i := slices.IndexFunc(es.Events, func(e EventSpec) bool { return e.Name == spec.Name })
			es.Events[i].SwitchedOn = true
		}
		sort.Strings(inst.Namespaces)
		es.Instances = append(es.Instances, inst)
	}
	sort.Strings(order)
	out := make([]EventSource, 0, len(order))
	for _, p := range order {
		out = append(out, *byPlugin[p])
	}
	return out, nil
}

func policyTrigger(report *pluginserve.ServedTools, name string) *pluginserve.TriggerSummary {
	i := slices.IndexFunc(report.Policy.Triggers, func(t pluginserve.TriggerSummary) bool { return t.Name == name })
	if i < 0 {
		return nil
	}
	return &report.Policy.Triggers[i]
}

// stringsParam reads a list parameter a runner's policy set for a trigger.
func stringsParam(policy *pluginserve.TriggerSummary, name string) []string {
	if policy == nil {
		return nil
	}
	raw, _ := policy.Params[name].([]any)
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		if s, ok := v.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}

// mergeTrigger adds one runner's view of a trigger to its plugin's list: a trigger or condition is allowed when any runner's policy runs it.
func mergeTrigger(es *EventSource, spec pluginsdk.TriggerSpec, policy *pluginserve.TriggerSummary) {
	i := slices.IndexFunc(es.Events, func(e EventSpec) bool { return e.Name == spec.Name })
	if i < 0 {
		targets := make([]string, 0, len(spec.Targets))
		for _, t := range spec.Targets {
			targets = append(targets, string(t))
		}
		es.Events = append(es.Events, EventSpec{Name: spec.Name, Title: spec.Title, Description: spec.Description, Targets: targets})
		i = len(es.Events) - 1
	}
	e := &es.Events[i]
	e.Allowed = e.Allowed || policy != nil
	runs := stringsParam(policy, "conditions")
	for _, c := range spec.Conditions {
		allowed := policy != nil && (len(runs) == 0 || slices.Contains(runs, c))
		j := slices.IndexFunc(e.Conditions, func(x EventCondition) bool { return x.Name == c })
		if j < 0 {
			e.Conditions = append(e.Conditions, EventCondition{Name: c, Allowed: allowed})
		} else if allowed {
			e.Conditions[j].Allowed = true
		}
	}
}

// checkEventSources checks an event trigger against what exists now: a plugin trigger's sources have that plugin and its events, switched on or not; an alert trigger's sources are alert sources of that system.
func (s *Service) checkEventSources(ctx context.Context, tr Trigger) error {
	if tr.Type != TriggerEvent || tr.On == nil {
		return nil
	}
	on := tr.On
	switch on.SourceKind {
	case SourcePlugin:
		if s.triggers == nil {
			return invalid("trigger.on", ErrActionsUnavailable.Error())
		}
		served, err := s.store.servedSources(ctx)
		if err != nil {
			return err
		}
		var candidates []string
		for _, src := range served {
			if src.plugin == on.Plugin {
				candidates = append(candidates, src.name)
			}
		}
		for _, name := range on.Sources {
			if !slices.Contains(candidates, name) {
				return invalid("trigger.on.sources", fmt.Sprintf("%q is not served by a runner with the %s plugin", name, on.Plugin))
			}
		}
		if len(on.Sources) > 0 {
			candidates = on.Sources
		}
		if len(candidates) == 0 {
			return invalid("trigger.on.plugin", "no runner serves a source with the "+on.Plugin+" plugin")
		}
		for _, event := range on.Events {
			if !s.someRunnerSends(ctx, candidates, event) {
				return invalid("trigger.on.events", fmt.Sprintf("no runner for these sources reports %q and allows it in its policy", event))
			}
		}
	case SourceAlert:
		names, err := s.alertInstances(ctx, on.Plugin)
		if err != nil {
			return err
		}
		if len(names) == 0 {
			return invalid("trigger.on.plugin", notReady(on.Plugin))
		}
		for _, name := range on.Sources {
			if !slices.ContainsFunc(names, func(n string) bool { return strings.EqualFold(n, name) }) {
				return invalid("trigger.on.sources", fmt.Sprintf("%s does not send %s here any more; choose another source", name, whatArrives(on.Plugin)))
			}
		}
	}
	return nil
}

// someRunnerSends reports whether one of the sources has the event's trigger and condition, with its runner's policy running them or, for one that is switched off, nothing known against them.
func (s *Service) someRunnerSends(ctx context.Context, sources []string, event string) bool {
	trigger, condition, _ := strings.Cut(event, "/")
	for _, name := range sources {
		o, err := s.offered(ctx, name)
		if err != nil {
			continue
		}
		report := o.served
		i := slices.IndexFunc(report.Triggers, func(t pluginsdk.TriggerSpec) bool { return t.Name == trigger })
		policy := policyTrigger(report, trigger)
		if i < 0 || policy == nil {
			continue
		}
		if condition == "" {
			return true
		}
		spec := report.Triggers[i]
		runs := stringsParam(policy, "conditions")
		if (len(spec.Conditions) == 0 || slices.Contains(spec.Conditions, condition)) &&
			(len(runs) == 0 || slices.Contains(runs, condition)) {
			return true
		}
	}
	return false
}

// alertInstances lists the names an alert trigger for a system can hear from: its watched sources and its alert sources.
func (s *Service) alertInstances(ctx context.Context, provider string) ([]string, error) {
	watched, err := s.watchableSources(ctx, provider)
	if err != nil {
		return nil, err
	}
	alerts, err := s.ListAlertSources(ctx, false)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, w := range watched {
		names = append(names, w.name)
	}
	for _, a := range alerts {
		if a.Provider == provider {
			names = append(names, a.Name)
		}
	}
	return names, nil
}

// alertSystemName is an alerting system's name as people write it.
func alertSystemName(provider string) string {
	switch provider {
	case ProviderAlertmanager:
		return "Alertmanager"
	case ProviderGrafana:
		return "Grafana"
	case ProviderDatadog:
		return "Datadog"
	}
	return provider
}

// whatArrives is what a provider's alert sources send, for the middle of a sentence.
func whatArrives(provider string) string {
	if provider == ProviderGeneric {
		return "webhook requests"
	}
	return alertSystemName(provider) + " alerts"
}

// notReady says how to make an alerting system ready, for a task that chose it too early.
func notReady(provider string) string {
	if _, ok := watchTools[provider]; ok {
		return fmt.Sprintf("%s alerts are not set up yet: connect a %s source with its alert tools on, or set up its alerts under When, then save again", alertSystemName(provider), alertSystemName(provider))
	}
	return capitalize(whatArrives(provider)) + " are not set up yet: set them up under When, then save again"
}
