package kafkaconnect

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Triggers poll the Connect workers and report connectors and tasks that fail as typed events. They only ever read, and never read a connector's config. Which triggers run, and their parameters, comes from the runner's own local policy, never from Marmot.

const (
	triggerConnectorFailed = "connector_failed"
	triggerTaskFailed      = "task_failed"
	conditionFailed        = "failed"

	defaultPollSeconds = 60
	minPollSeconds     = 10
	maxPollSeconds     = 3600
)

func triggerParams() []pluginsdk.ToolParam {
	return []pluginsdk.ToolParam{
		{Name: "connectors", Description: "Names of the connectors to watch. Defaults to every connector on the cluster", Type: pluginsdk.ParamStringList, MaxItems: pluginsdk.MaxListParamItems, MaxLength: connectorParam.MaxLength, Pattern: connectorParam.Pattern},
		{Name: "poll_seconds", Description: "Seconds between polls. Defaults to 60", Type: pluginsdk.ParamInt, Min: minPollSeconds, Max: maxPollSeconds},
	}
}

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{
		{
			Name:        triggerConnectorFailed,
			Version:     1,
			Title:       "Connector failed",
			Description: "Polls Kafka Connect and fires once each time a watched connector instance moves into the FAILED state. A connector that recovers and fails again fires again. Connectors already failed when the watch starts are not reported. The detail carries the start of the failure trace.",
			Targets:     []pluginsdk.TargetKind{kindConnector},
			Conditions:  []string{conditionFailed},
			Params:      triggerParams(),
		},
		{
			Name:        triggerTaskFailed,
			Version:     1,
			Title:       "Task failed",
			Description: "Polls Kafka Connect and fires once each time a task of a watched connector moves into the FAILED state. A task that is restarted and fails again fires again. Tasks already failed when the watch starts are not reported. The detail carries the start of the failure trace.",
			Targets:     []pluginsdk.TargetKind{kindTask},
			Conditions:  []string{conditionFailed},
			Params:      triggerParams(),
		},
	}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch polls Kafka Connect until ctx ends, emitting an event for each connector or task that newly fails.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerConnectorFailed && trigger != triggerTaskFailed {
		return fmt.Errorf("unknown trigger %q", trigger)
	}
	src := &Source{}
	if _, err := src.Validate(rawConfig); err != nil {
		return err
	}
	cfg := src.config
	w := newWatch(newClient(cfg.Host, cfg.Username, cfg.Password, cfg.VerifySSL), trigger, params)
	interval := time.Duration(defaultPollSeconds) * time.Second
	if n, ok := params["poll_seconds"].(int64); ok && n > 0 {
		interval = time.Duration(n) * time.Second
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := w.poll(ctx, time.Now(), emit); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			// A failed poll is retried at the next tick against the states last seen, so a blip in the REST API neither ends the watch nor loses a failure.
			log.Warn().Err(err).Msg("Polling Kafka Connect failed")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

type watch struct {
	c       *client
	trigger string
	// only holds the watched connector names, or is nil to watch all of them.
	only map[string]bool
	// states is the last state seen for each connector or task, keyed by connector name and, for tasks, the task id.
	states map[string]string
	// primed is set after the first good poll, whose failures are history rather than news.
	primed bool
}

func newWatch(c *client, trigger string, params map[string]any) *watch {
	w := &watch{c: c, trigger: trigger, states: map[string]string{}}
	if names, ok := params["connectors"].([]string); ok && len(names) > 0 {
		w.only = make(map[string]bool, len(names))
		for _, n := range names {
			w.only[n] = true
		}
	}
	return w
}

// observation is one connector instance or task as one poll saw it.
type observation struct {
	connector     string
	connectorType string
	task          int // -1 for the connector instance
	state         string
	workerID      string
	trace         string
}

func (o observation) key() string {
	if o.task < 0 {
		return o.connector
	}
	return o.connector + "\x00" + strconv.Itoa(o.task)
}

// poll reads every connector's status and emits an event for each watched instance or task that has moved into FAILED since the last poll.
func (w *watch) poll(ctx context.Context, now time.Time, emit func(pluginsdk.TriggerEvent) error) error {
	statuses, err := w.c.connectorStatuses(ctx)
	if err != nil {
		return fmt.Errorf("reading connector statuses: %w", err)
	}
	seen := make(map[string]string, len(w.states))
	for name, s := range statuses {
		if w.only != nil && !w.only[name] {
			continue
		}
		for _, o := range w.observe(name, s) {
			key := o.key()
			previous, known := w.states[key]
			seen[key] = o.state
			// Before the first poll there is nothing to compare with; after it, an instance or task that is new counts as moving from nothing.
			if !w.primed || o.state != stateFailed || (known && previous == stateFailed) {
				continue
			}
			if err := emit(w.event(o, previous, now)); err != nil {
				// The states stay as the last good poll left them, so the next poll tries again.
				return fmt.Errorf("emitting an event for %s: %w", label(name), err)
			}
		}
	}
	// A connector or task that is gone is forgotten, so one created again under the same name starts afresh.
	w.states = seen
	w.primed = true
	return nil
}

func (w *watch) observe(name string, s connectorStatus) []observation {
	connectorType := strings.ToLower(s.Type)
	if w.trigger == triggerConnectorFailed {
		return []observation{{connector: name, connectorType: connectorType, task: -1, state: s.Connector.State, workerID: s.Connector.WorkerID, trace: s.Connector.Trace}}
	}
	out := make([]observation, 0, len(s.Tasks))
	for _, t := range s.Tasks {
		out = append(out, observation{connector: name, connectorType: connectorType, task: t.ID, state: t.State, workerID: t.WorkerID, trace: t.Trace})
	}
	return out
}

// event describes one move into FAILED. The time it was seen is part of the fingerprint, so a task that is restarted and fails again is its own event.
func (w *watch) event(o observation, previous string, now time.Time) pluginsdk.TriggerEvent {
	facts := map[string]any{
		"condition": conditionFailed,
		"connector": clipBytes(o.connector, pluginsdk.MaxTriggerFactLength),
		"state":     o.state,
	}
	if previous != "" {
		facts["previous_state"] = previous
	}
	if o.connectorType != "" {
		facts["connector_type"] = o.connectorType
	}
	if o.workerID != "" {
		facts["worker_id"] = clipBytes(o.workerID, pluginsdk.MaxTriggerFactLength)
	}
	target := pluginsdk.TriggerTarget{Kind: kindConnector, Name: o.connector}
	taskID := ""
	if o.task >= 0 {
		facts["task_id"] = int64(o.task)
		taskID = strconv.Itoa(o.task)
		target = pluginsdk.TriggerTarget{Kind: kindTask, Namespace: o.connector, Name: "task-" + taskID}
	}
	return pluginsdk.TriggerEvent{
		Trigger:     w.trigger,
		Target:      target,
		Facts:       facts,
		ObservedAt:  now,
		Fingerprint: pluginsdk.TriggerFingerprint(w.trigger, o.connector, taskID, previous+">"+o.state, now.UTC().Format(time.RFC3339)),
		// The trace is written by the connector and can quote anything it was handed, so it goes only in the untrusted detail, cut short.
		Detail: clipBytes(strings.TrimSpace(o.trace), pluginsdk.MaxTriggerDetail),
	}
}

// clipBytes cuts s to at most n bytes on a character boundary.
func clipBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
