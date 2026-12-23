package tasks

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/marmotdata/marmot/internal/core/tasks/agent"
)

// An event trigger says where the events that start a task come from and which of them count. Every kind is chosen, matched and rate controlled the same way: Marmot's own catalogue and pipelines, a plugin a customer's runner serves (such as Kubernetes), or an alerting system or anything else that sends a signed request to one of the instance's alert sources. Marmot watches what the catalogue records about assets, never the data inside them: there is no row-level event.

// Event source kinds.
const (
	SourceCatalogue = "catalogue"
	SourcePipelines = "pipelines"
	SourcePlugin    = "plugin"
	SourceAlert     = "alert"
)

// SourceKinds lists the kinds, in the order the picker shows them.
var SourceKinds = []string{SourceCatalogue, SourcePipelines, SourcePlugin, SourceAlert}

// Catalogue and pipeline events.
const (
	EventAssetCreated       = "asset.created"
	EventAssetSchemaChanged = "asset.schema_changed"
	EventAssetUpdated       = "asset.updated"
	EventAssetDeleted       = "asset.deleted"
	EventLineageChanged     = "lineage.changed"
	EventIngestionFinished  = "ingestion.finished"
)

// Alert events: an alert starts firing, or resolves.
const (
	EventAlertFiring   = "alert.firing"
	EventAlertResolved = "alert.resolved"
)

// EventWebhookReceived is a signed request to a generic webhook. What it says is for the agent to read, so a trigger narrows only to the webhooks it names.
const EventWebhookReceived = "webhook.received"

// CatalogueEvents lists the catalogue's events.
var CatalogueEvents = []string{EventAssetCreated, EventAssetSchemaChanged, EventAssetUpdated, EventAssetDeleted, EventLineageChanged}

// PipelineEvents lists the pipelines' events.
var PipelineEvents = []string{EventIngestionFinished}

// AlertEvents lists the events of an alerting system's alert sources.
var AlertEvents = []string{EventAlertFiring, EventAlertResolved}

// WebhookEvents lists a generic webhook's events.
var WebhookEvents = []string{EventWebhookReceived}

// eventsFrom lists the events the alert sources of a provider send.
func eventsFrom(provider string) []string {
	if provider == ProviderGeneric {
		return WebhookEvents
	}
	return AlertEvents
}

// Events lists every Marmot event, for capabilities.
var Events = append(slices.Clone(CatalogueEvents), PipelineEvents...)

// Pipeline run results a pipelines trigger can keep.
const (
	ResultSucceeded = "succeeded"
	ResultFailed    = "failed"
)

// Repeat controls: whether the same problem reported again starts the task.
const (
	RepeatEveryTime     = "every_time"
	RepeatAfterCooldown = "after_cooldown"
)

// Concurrency controls: what an event does while a run waits or runs.
const (
	// ConcurrencyCoalesce folds every event into one waiting run, given to the agent as a list.
	ConcurrencyCoalesce = "coalesce"
	// ConcurrencyQueue runs once for each event, one after another.
	ConcurrencyQueue = "queue"
	// ConcurrencyIgnore drops events while a run waits or runs.
	ConcurrencyIgnore = "ignore"
)

const (
	defaultEventCooldownSeconds = 1800
	minCooldownSeconds          = 60
	maxCooldownSeconds          = 86400
	defaultQueueLimit           = 10
	maxQueueLimit               = 50
	// FloodThreshold is how many events a task may receive in a minute; past it events are held for a person to look at rather than run.
	FloodThreshold = 50
	floodWindow    = 60 // seconds
	maxTriggerList = 20
	maxMatchers    = 20
)

var (
	labelNamePattern  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,99}$`)
	pluginNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,99}$`)
)

func (m *LabelMatcher) matches(labels map[string]string) bool {
	v := labels[m.Name]
	switch m.Op {
	case "=":
		return v == m.Value
	case "!=":
		return v != m.Value
	}
	if m.re == nil {
		re, err := regexp.Compile("^(?:" + m.Value + ")$")
		if err != nil {
			// Checked when saved; a matcher that no longer compiles matches nothing rather than everything.
			return false
		}
		m.re = re
	}
	ok := m.re.MatchString(v)
	if m.Op == "!~" {
		return !ok
	}
	return ok
}

func matchesLabels(matchers []LabelMatcher, labels map[string]string) bool {
	for i := range matchers {
		if !matchers[i].matches(labels) {
			return false
		}
	}
	return true
}

// validateEventTrigger checks a trigger's shape. Whether its sources and events exist is checked against the runners and alert sources by checkEventSources.
func validateEventTrigger(in *EventTrigger) (*EventTrigger, error) {
	if in == nil {
		return nil, invalid("trigger.on", "is required: say where the events come from")
	}
	out := &EventTrigger{SourceKind: in.SourceKind, Plugin: strings.TrimSpace(in.Plugin), Sources: []string{}}
	var err error
	if out.Events, err = cleanList("trigger.on.events", in.Events, maxTriggerList); err != nil {
		return nil, err
	}
	if len(out.Events) == 0 {
		return nil, invalid("trigger.on.events", "needs at least one event")
	}
	if out.Sources, err = cleanList("trigger.on.sources", in.Sources, maxTriggerList); err != nil {
		return nil, err
	}
	f := in.Filter
	only := func(allowed ...string) error {
		set := map[string]bool{
			"namespaces": len(f.Namespaces) > 0, "kinds": len(f.Kinds) > 0, "name_prefix": f.NamePrefix != "",
			"matchers": len(f.Matchers) > 0, "severities": len(f.Severities) > 0, "asset_types": len(f.AssetTypes) > 0,
			"providers": len(f.Providers) > 0, "pipelines": len(f.Pipelines) > 0, "result": f.Result != "",
		}
		for name, used := range set {
			if used && !slices.Contains(allowed, name) {
				return invalid("trigger.on.filter."+name, "does not apply to "+out.SourceKind+" events")
			}
		}
		return nil
	}
	eventsIn := func(known []string) error {
		for _, e := range out.Events {
			if !slices.Contains(known, e) {
				return invalid("trigger.on.events", fmt.Sprintf("%q is not one of %s", e, strings.Join(known, ", ")))
			}
		}
		return nil
	}
	switch out.SourceKind {
	case SourceCatalogue:
		if out.Plugin != "" || len(out.Sources) > 0 {
			return nil, invalid("trigger.on", "catalogue events have no plugin or sources")
		}
		if err := eventsIn(CatalogueEvents); err != nil {
			return nil, err
		}
		if err := only("asset_types", "providers"); err != nil {
			return nil, err
		}
		if out.Filter.AssetTypes, err = cleanList("trigger.on.filter.asset_types", f.AssetTypes, maxFilterValues); err != nil {
			return nil, err
		}
		if out.Filter.Providers, err = cleanList("trigger.on.filter.providers", f.Providers, maxFilterValues); err != nil {
			return nil, err
		}
	case SourcePipelines:
		if out.Plugin != "" || len(out.Sources) > 0 {
			return nil, invalid("trigger.on", "pipeline events have no plugin or sources")
		}
		if err := eventsIn(PipelineEvents); err != nil {
			return nil, err
		}
		if err := only("pipelines", "result"); err != nil {
			return nil, err
		}
		if out.Filter.Pipelines, err = cleanList("trigger.on.filter.pipelines", f.Pipelines, maxFilterValues); err != nil {
			return nil, err
		}
		switch f.Result {
		case "", ResultSucceeded, ResultFailed:
			out.Filter.Result = f.Result
		default:
			return nil, invalid("trigger.on.filter.result", "must be succeeded, failed or empty for any")
		}
	case SourcePlugin:
		if !pluginNamePattern.MatchString(out.Plugin) {
			return nil, invalid("trigger.on.plugin", "is not a plugin name")
		}
		for _, e := range out.Events {
			trigger, condition, _ := strings.Cut(e, "/")
			if !actionNamePattern.MatchString(trigger) || (condition != "" && !actionNamePattern.MatchString(condition)) {
				return nil, invalid("trigger.on.events", fmt.Sprintf("%q is not a trigger, or a trigger and condition", e))
			}
		}
		if err := only("namespaces", "kinds", "name_prefix"); err != nil {
			return nil, err
		}
		if out.Filter.Namespaces, err = cleanList("trigger.on.filter.namespaces", f.Namespaces, maxTriggerList); err != nil {
			return nil, err
		}
		if out.Filter.Kinds, err = cleanList("trigger.on.filter.kinds", f.Kinds, maxTriggerList); err != nil {
			return nil, err
		}
		out.Filter.NamePrefix = strings.TrimSpace(f.NamePrefix)
		if err := checkText("trigger.on.filter.name_prefix", out.Filter.NamePrefix, 0, 253, false); err != nil {
			return nil, err
		}
	case SourceAlert:
		if !slices.Contains(AlertProviders, out.Plugin) {
			return nil, invalid("trigger.on.plugin", "must be "+strings.Join(AlertProviders, ", "))
		}
		if err := eventsIn(eventsFrom(out.Plugin)); err != nil {
			return nil, err
		}
		if out.Plugin == ProviderGeneric {
			// The payload is whatever its sender writes, so there is nothing in it to filter on
			if err := only(); err != nil {
				return nil, err
			}
			break
		}
		if err := only("matchers", "severities", "namespaces", "kinds", "name_prefix"); err != nil {
			return nil, err
		}
		if out.Filter.Severities, err = cleanList("trigger.on.filter.severities", f.Severities, maxTriggerList); err != nil {
			return nil, err
		}
		if out.Filter.Namespaces, err = cleanList("trigger.on.filter.namespaces", f.Namespaces, maxTriggerList); err != nil {
			return nil, err
		}
		if out.Filter.Kinds, err = cleanList("trigger.on.filter.kinds", f.Kinds, maxTriggerList); err != nil {
			return nil, err
		}
		out.Filter.NamePrefix = strings.TrimSpace(f.NamePrefix)
		if len(f.Matchers) > maxMatchers {
			return nil, invalid("trigger.on.filter.matchers", fmt.Sprintf("must have at most %d entries", maxMatchers))
		}
		for i, m := range f.Matchers {
			field := fmt.Sprintf("trigger.on.filter.matchers[%d]", i)
			if !labelNamePattern.MatchString(m.Name) {
				return nil, invalid(field+".name", "is not a label name")
			}
			if err := checkText(field+".value", m.Value, 0, 500, false); err != nil {
				return nil, err
			}
			switch m.Op {
			case "=", "!=":
			case "=~", "!~":
				if _, err := regexp.Compile("^(?:" + m.Value + ")$"); err != nil {
					return nil, invalid(field+".value", "is not a regular expression")
				}
			default:
				return nil, invalid(field+".op", "must be =, !=, =~ or !~")
			}
			out.Filter.Matchers = append(out.Filter.Matchers, LabelMatcher{Name: m.Name, Op: m.Op, Value: m.Value})
		}
	default:
		return nil, invalid("trigger.on.source_kind", "must be "+strings.Join(SourceKinds, ", "))
	}
	return out, nil
}

// repeats reports whether a trigger's events are reported again while the same problem lasts, as cluster problems and alerts are. Marmot's own events and webhook requests each describe something that happened once.
func (on *EventTrigger) repeats() bool {
	return on.SourceKind == SourcePlugin || (on.SourceKind == SourceAlert && on.Plugin != ProviderGeneric)
}

// rateControls fills and checks how often an event trigger may start the task. Unless the trigger says otherwise, the same problem reported again starts it at most every half hour for events that repeat and every time for the rest.
func rateControls(in Trigger, repeats bool) (Trigger, error) {
	out := in
	if out.Repeat == "" {
		if out.CooldownSeconds > 0 || repeats {
			out.Repeat = RepeatAfterCooldown
		} else {
			out.Repeat = RepeatEveryTime
		}
	}
	switch out.Repeat {
	case RepeatEveryTime:
		out.CooldownSeconds = 0
	case RepeatAfterCooldown:
		if out.CooldownSeconds == 0 {
			out.CooldownSeconds = defaultEventCooldownSeconds
		}
		if out.CooldownSeconds < minCooldownSeconds || out.CooldownSeconds > maxCooldownSeconds {
			return Trigger{}, invalid("trigger.cooldown_seconds", fmt.Sprintf("must be between %d and %d", minCooldownSeconds, maxCooldownSeconds))
		}
	default:
		return Trigger{}, invalid("trigger.repeat", "must be every_time or after_cooldown")
	}
	switch out.Concurrency {
	case "":
		out.Concurrency = ConcurrencyCoalesce
	case ConcurrencyCoalesce, ConcurrencyQueue, ConcurrencyIgnore:
	default:
		return Trigger{}, invalid("trigger.concurrency", "must be coalesce, queue or ignore")
	}
	if out.QueueLimit == 0 {
		out.QueueLimit = defaultQueueLimit
	}
	if out.QueueLimit < 1 || out.QueueLimit > maxQueueLimit {
		return Trigger{}, invalid("trigger.queue_limit", fmt.Sprintf("must be between 1 and %d", maxQueueLimit))
	}
	return out, nil
}

// incoming is one event as triggers match it.
type incoming struct {
	kind   string
	plugin string
	// source is the runner source or alert source it came through.
	source string
	// event is its name: a catalogue event, ingestion.finished, a plugin's trigger, alert.firing or alert.resolved, or webhook.received.
	event     string
	condition string
	target    *agent.AlertTarget
	labels    map[string]string
	// catalog is a catalogue or pipeline event, with the attributes its filters match on.
	catalog *CatalogEvent
	// assets is what a catalogue event is about: one asset, or the ends of an edge.
	assets []assetKind
	result string
	alert  *AlertEvent
	// fingerprint identifies the same problem from the same source.
	fingerprint string
}

// assetKind is what a catalogue filter narrows by.
type assetKind struct {
	typ       string
	providers []string
}

// in reports whether an asset passes a filter's types and providers.
func (k assetKind) in(f *Filters) bool {
	return (len(f.AssetTypes) == 0 || slices.Contains(f.AssetTypes, k.typ)) &&
		(len(f.Providers) == 0 || slices.ContainsFunc(k.providers, func(p string) bool { return slices.Contains(f.Providers, p) }))
}

// matches reports whether an event starts a task with this trigger.
func (on *EventTrigger) matches(ev *incoming) bool {
	if on == nil || on.SourceKind != ev.kind {
		return false
	}
	switch ev.kind {
	case SourcePlugin, SourceAlert:
		if len(on.Sources) > 0 {
			if !slices.Contains(on.Sources, ev.source) {
				return false
			}
		} else if on.Plugin != ev.plugin {
			return false
		}
		if ev.kind == SourceAlert && on.Plugin != ev.plugin {
			return false
		}
	}
	if !slices.ContainsFunc(on.Events, func(e string) bool {
		return e == ev.event || (ev.condition != "" && e == ev.event+"/"+ev.condition)
	}) {
		return false
	}
	f := on.Filter
	switch ev.kind {
	case SourceCatalogue:
		if len(f.AssetTypes)+len(f.Providers) > 0 && !slices.ContainsFunc(ev.assets, func(k assetKind) bool { return k.in(&f) }) {
			return false
		}
	case SourcePipelines:
		if f.Result != "" && f.Result != ev.result {
			return false
		}
		pipeline := ""
		if ev.catalog != nil {
			pipeline = ev.catalog.Pipeline
		}
		if len(f.Pipelines) > 0 && (pipeline == "" || !slices.Contains(f.Pipelines, pipeline)) {
			return false
		}
	case SourceAlert:
		if !matchesLabels(f.Matchers, ev.labels) {
			return false
		}
		if len(f.Severities) > 0 && !slices.Contains(f.Severities, ev.labels["severity"]) {
			return false
		}
	}
	if len(f.Namespaces)+len(f.Kinds) > 0 || f.NamePrefix != "" {
		if ev.target == nil {
			return false
		}
		if len(f.Namespaces) > 0 && !slices.Contains(f.Namespaces, ev.target.Namespace) {
			return false
		}
		if len(f.Kinds) > 0 && !slices.Contains(f.Kinds, ev.target.Kind) && !slices.Contains(f.Kinds, kindName(ev.target.Kind)) {
			return false
		}
		if !strings.HasPrefix(ev.target.Name, f.NamePrefix) {
			return false
		}
	}
	return true
}

// repeatKey is what makes two events the same problem, for the repeat control: the same object on the same source for a plugin, the same alert (its labels) for an alerting system, the same asset or the same pipeline for Marmot's own events.
func (ev *incoming) repeatKey() string {
	switch ev.kind {
	case SourcePlugin:
		if ev.target != nil {
			return "plugin|" + ev.source + "|" + targetKey(ev.target)
		}
	case SourceAlert:
		return "alert|" + ev.source + "|" + ev.event + "|" + ev.fingerprint
	case SourceCatalogue:
		if ev.catalog != nil {
			return "catalogue|" + ev.event + "|" + ev.catalog.MRN + "|" + ev.catalog.SourceMRN
		}
	case SourcePipelines:
		if ev.catalog != nil {
			return "pipelines|" + ev.catalog.Pipeline + "|" + ev.result
		}
	}
	return ev.kind + "|" + ev.fingerprint
}

// SameProblem says, for a source kind, what makes two events the same problem, for the repeat control.
func SameProblem(kind string) string {
	switch kind {
	case SourcePlugin:
		return "the same object on the same source"
	case SourceAlert:
		return "the same alert, by its labels, from the same alert source"
	case SourceCatalogue:
		return "the same change to the same asset"
	case SourcePipelines:
		return "the same pipeline finishing with the same result"
	}
	return ""
}
