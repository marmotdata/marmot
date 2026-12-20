package pulsar

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Triggers poll Pulsar and report subscriptions falling behind and functions or connectors failing, as typed events. They only ever read. Which triggers run, and their parameters, comes from the runner's own local policy, never from Marmot.

const (
	triggerBacklog = "subscription_backlog_high"
	triggerFailing = "component_failing"

	conditionBacklog       = "backlog_over_threshold"
	conditionInstanceError = "instance_error"
	conditionExceptions    = "exceptions"

	defaultIntervalMinutes  = 5
	maxIntervalMinutes      = 60
	defaultBacklogThreshold = 10000
	maxBacklogThreshold     = 1 << 50
)

var failingConditions = []string{conditionInstanceError, conditionExceptions}

var namespacesTriggerParam = pluginsdk.ToolParam{
	Name: "namespaces", Description: "Namespaces to watch, as tenant/namespace. Defaults to every namespace the pipeline catalogs", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 512,
}

var intervalTriggerParam = pluginsdk.ToolParam{
	Name: "interval_minutes", Description: "Minutes between polls. Defaults to 5", Type: pluginsdk.ParamInt, Min: 1, Max: maxIntervalMinutes,
}

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{
		{
			Name:        triggerBacklog,
			Version:     1,
			Title:       "Subscription backlog high",
			Description: "Polls the stats of each persistent topic in the watched namespaces and fires once when a subscription's backlog rises above the threshold. It clears when the backlog falls back to the threshold or below, and can fire again after that.",
			Targets:     []pluginsdk.TargetKind{kindSubscription},
			Conditions:  []string{conditionBacklog},
			Params: []pluginsdk.ToolParam{
				namespacesTriggerParam,
				{Name: "threshold", Description: "Backlog in messages above which a subscription fires. Defaults to 10000", Type: pluginsdk.ParamInt, Min: 1, Max: maxBacklogThreshold},
				intervalTriggerParam,
			},
		},
		{
			Name:        triggerFailing,
			Version:     1,
			Title:       "Function or connector failing",
			Description: "Polls the status of each function, source and sink in the watched namespaces. It fires once when an instance reports an error, and once for each new exception an instance records. An instance whose error clears can fire again later.",
			Targets:     []pluginsdk.TargetKind{kindFunction, kindSource, kindSink},
			Conditions:  failingConditions,
			Params: []pluginsdk.ToolParam{
				namespacesTriggerParam,
				{Name: "conditions", Description: "Conditions to report. Defaults to both", Type: pluginsdk.ParamEnumList, MaxItems: len(failingConditions), Enum: failingConditions},
				intervalTriggerParam,
			},
		},
	}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch polls Pulsar until ctx ends, emitting an event for each new condition.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerBacklog && trigger != triggerFailing {
		return fmt.Errorf("unknown trigger %q", trigger)
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return err
	}
	w, err := newWatch(s.client(ctx, config, ""), config, trigger, params)
	if err != nil {
		return err
	}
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
			// A failed poll is retried at the next tick, so a blip in the admin API does not end the watch.
			log.Warn().Err(err).Msg("Polling Pulsar failed")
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
	config     *Config
	trigger    string
	namespaces []namespaceName
	threshold  int64
	conditions []string
	// active holds the fingerprints already reported that still hold, so each condition is reported once.
	active map[string]bool
}

func newWatch(c *client, config *Config, trigger string, params map[string]any) (*watch, error) {
	w := &watch{c: c, config: config, trigger: trigger, threshold: defaultBacklogThreshold, conditions: failingConditions, active: map[string]bool{}}
	if v, ok := params["namespaces"].([]string); ok {
		for _, raw := range v {
			ns, err := parseNamespace(raw)
			if err != nil {
				return nil, err
			}
			w.namespaces = append(w.namespaces, ns)
		}
	}
	if n, ok := params["threshold"].(int64); ok {
		w.threshold = n
	}
	if v, ok := params["conditions"].([]string); ok && len(v) > 0 {
		w.conditions = v
	}
	return w, nil
}

// watchedNamespaces is the namespaces param, or every namespace the discovery config covers.
func (w *watch) watchedNamespaces(ctx context.Context) ([]namespaceName, error) {
	if len(w.namespaces) > 0 {
		return w.namespaces, nil
	}
	d := &discovery{config: w.config}
	tenants, err := w.c.listTenants(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing Pulsar tenants: %w", err)
	}
	sort.Strings(tenants)
	var out []namespaceName
	for _, tenant := range tenants {
		if !d.wantTenant(tenant) {
			continue
		}
		names, err := w.c.listNamespaces(ctx, tenant)
		if err != nil {
			return nil, fmt.Errorf("listing the namespaces of Pulsar tenant %s: %w", tenant, err)
		}
		sort.Strings(names)
		for _, name := range names {
			if !d.wantNamespace(name) {
				continue
			}
			ns, err := parseNamespace(name)
			if err != nil {
				return nil, err
			}
			out = append(out, ns)
		}
	}
	return out, nil
}

// poll reads every watched namespace once and emits what newly holds.
func (w *watch) poll(ctx context.Context, now time.Time, emit func(pluginsdk.TriggerEvent) error) error {
	namespaces, err := w.watchedNamespaces(ctx)
	if err != nil {
		return err
	}
	var events []pluginsdk.TriggerEvent
	for _, ns := range namespaces {
		var found []pluginsdk.TriggerEvent
		if w.trigger == triggerBacklog {
			found, err = w.backlogEvents(ctx, ns, now)
		} else {
			found, err = w.failingEvents(ctx, ns, now)
		}
		if err != nil {
			return err
		}
		events = append(events, found...)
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
	// A condition that no longer holds clears, so it can fire again later.
	for fp := range w.active {
		if !holding[fp] {
			delete(w.active, fp)
		}
	}
	return nil
}

func (w *watch) backlogEvents(ctx context.Context, ns namespaceName, now time.Time) ([]pluginsdk.TriggerEvent, error) {
	partitioned, err := w.c.listPartitionedTopics(ctx, persistent, ns)
	if err != nil {
		return nil, fmt.Errorf("listing the partitioned topics of %s: %w", ns, err)
	}
	plain, err := w.c.listTopics(ctx, persistent, ns)
	if err != nil {
		return nil, fmt.Errorf("listing the topics of %s: %w", ns, err)
	}
	isPartitioned := map[string]bool{}
	var topics []topicName
	for _, name := range partitioned {
		t, err := parseTopic(name)
		if err != nil {
			return nil, err
		}
		isPartitioned[t.String()] = true
		topics = append(topics, t)
	}
	for _, name := range plain {
		t, err := parseTopic(name)
		if err != nil {
			return nil, err
		}
		if isPartitioned[t.parent().String()] {
			continue
		}
		topics = append(topics, t)
	}

	var out []pluginsdk.TriggerEvent
	for _, t := range topics {
		if !w.config.IncludeSystem && strings.HasPrefix(t.Local, "__") {
			continue
		}
		stats, err := w.c.stats(ctx, t, isPartitioned[t.String()])
		if err != nil {
			return nil, fmt.Errorf("reading the stats of %s: %w", t, err)
		}
		for _, sub := range sortedKeys(stats.Subscriptions) {
			s := stats.Subscriptions[sub]
			if s.MsgBacklog <= w.threshold {
				continue
			}
			out = append(out, pluginsdk.TriggerEvent{
				Trigger: triggerBacklog,
				Target:  pluginsdk.TriggerTarget{Kind: kindSubscription, Namespace: t.String(), Name: sub},
				Facts: map[string]any{
					"condition":          conditionBacklog,
					"topic":              t.String(),
					"msg_backlog":        s.MsgBacklog,
					"backlog_size_bytes": s.BacklogSize,
					"threshold":          w.threshold,
					"consumers":          int64(len(s.Consumers)),
				},
				ObservedAt:  now,
				Fingerprint: pluginsdk.TriggerFingerprint(triggerBacklog, t.String(), sub),
			})
		}
	}
	return out, nil
}

func (w *watch) failingEvents(ctx context.Context, ns namespaceName, now time.Time) ([]pluginsdk.TriggerEvent, error) {
	var out []pluginsdk.TriggerEvent
	for _, kind := range []string{componentFunction, componentSource, componentSink} {
		names, err := w.c.listComponents(ctx, kind, ns)
		if err != nil {
			if noFunctionsWorker(err) {
				return nil, nil
			}
			return nil, fmt.Errorf("listing the %ss of %s: %w", kind, ns, err)
		}
		sort.Strings(names)
		for _, name := range names {
			st, err := w.c.componentStatus(ctx, kind, ns, name)
			if err != nil {
				return nil, fmt.Errorf("reading the status of %s %s/%s: %w", kind, ns, name, err)
			}
			out = append(out, componentEvents(kind, ns, name, st, w.conditions, now)...)
		}
	}
	return out, nil
}

// componentEvents returns the events a function's, source's or sink's status raises.
func componentEvents(kind string, ns namespaceName, name string, st *componentStatus, conditions []string, now time.Time) []pluginsdk.TriggerEvent {
	var out []pluginsdk.TriggerEvent
	for _, in := range st.Instances {
		instance := strconv.Itoa(in.InstanceID)
		event := func(condition, detail string, fingerprint ...string) pluginsdk.TriggerEvent {
			return pluginsdk.TriggerEvent{
				Trigger: triggerFailing,
				Target:  pluginsdk.TriggerTarget{Kind: componentKind(kind), Namespace: ns.String(), Name: name},
				Facts: map[string]any{
					"condition":    condition,
					"component":    kind,
					"instance":     int64(in.InstanceID),
					"running":      in.Status.Running,
					"num_restarts": in.Status.NumRestarts,
					"instances":    int64(st.NumInstances),
					"running_now":  int64(st.NumRunning),
				},
				ObservedAt:  now,
				Fingerprint: pluginsdk.TriggerFingerprint(append([]string{triggerFailing, condition, kind, ns.String(), name, instance}, fingerprint...)...),
				Detail:      detail,
			}
		}
		if slices.Contains(conditions, conditionInstanceError) && in.Status.Error != "" {
			out = append(out, event(conditionInstanceError, in.Status.Error))
		}
		if slices.Contains(conditions, conditionExceptions) {
			if latest, ok := newestException(in.Status); ok {
				// The exception's time is part of the fingerprint, so each new exception is its own event.
				out = append(out, event(conditionExceptions, latest.ExceptionString, strconv.FormatInt(latest.TimestampMs, 10)))
			}
		}
	}
	return out
}

func newestException(st instanceStatus) (exceptionInfo, bool) {
	var newest exceptionInfo
	found := false
	for _, e := range append(append([]exceptionInfo{}, st.LatestUserExceptions...), st.LatestSystemExceptions...) {
		if !found || e.TimestampMs > newest.TimestampMs {
			newest, found = e, true
		}
	}
	return newest, found
}
