package rabbitmq

import (
	"context"
	"fmt"
	"slices"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Triggers poll the management API and report queues that back up or lose their consumers as typed events. They only ever read. Which triggers run, and their parameters, comes from the runner's own local policy, never from Marmot.

const (
	triggerQueueUnhealthy = "queue_unhealthy"

	conditionDepthExceeded = "depth_exceeded"
	conditionNoConsumers   = "no_consumers"

	defaultDepthThreshold  = 1000
	maxDepthThreshold      = 1_000_000_000
	defaultIntervalSeconds = 60
	minIntervalSeconds     = 10
	maxIntervalSeconds     = 3600
)

var unhealthyConditions = []string{conditionDepthExceeded, conditionNoConsumers}

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{
		{
			Name:        triggerQueueUnhealthy,
			Version:     1,
			Title:       "Queue unhealthy",
			Description: "Polls RabbitMQ and fires once when a watched queue's depth goes above a threshold, or once when it is left with no consumers; a stream is watched only for consumers. It fires again only after the queue has recovered and the condition returns.",
			Targets:     []pluginsdk.TargetKind{kindQueue},
			Conditions:  unhealthyConditions,
			Params: []pluginsdk.ToolParam{
				{Name: "vhost", Description: "Virtual host to watch. Defaults to /", Type: pluginsdk.ParamString, MaxLength: maxNameLength},
				{Name: "queues", Description: "Queues to watch. Defaults to every queue in the virtual host", Type: pluginsdk.ParamStringList, MaxItems: pluginsdk.MaxListParamItems, MaxLength: maxNameLength},
				{Name: "conditions", Description: "Conditions to report. Defaults to both", Type: pluginsdk.ParamEnumList, MaxItems: len(unhealthyConditions), Enum: unhealthyConditions},
				{Name: "depth_threshold", Description: "Messages a queue may hold before depth_exceeded fires. Defaults to 1000", Type: pluginsdk.ParamInt, Min: 1, Max: maxDepthThreshold},
				{Name: "interval_seconds", Description: "Seconds between polls. Defaults to 60", Type: pluginsdk.ParamInt, Min: minIntervalSeconds, Max: maxIntervalSeconds},
			},
		},
	}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch polls RabbitMQ until ctx ends, emitting an event each time a watched queue becomes unhealthy.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerQueueUnhealthy {
		return fmt.Errorf("unknown trigger %q", trigger)
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return err
	}
	w := newWatch(newAPIClient(ctx, config), config.PageSize, params)
	interval := time.Duration(defaultIntervalSeconds) * time.Second
	if n, ok := params["interval_seconds"].(int64); ok {
		interval = time.Duration(n) * time.Second
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := w.poll(ctx, time.Now(), emit); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			// A failed poll is retried at the next tick, so a blip in the management API does not end the watch.
			log.Warn().Err(err).Msg("Polling RabbitMQ failed")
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
	pageSize   int
	vhost      string
	queues     []string
	conditions []string
	threshold  int64
	// active holds the fingerprints already reported that still hold, so each condition is reported once until it clears.
	active map[string]bool
}

func newWatch(c *client, pageSize int, params map[string]any) *watch {
	w := &watch{c: c, pageSize: pageSize, vhost: "/", conditions: unhealthyConditions, threshold: defaultDepthThreshold, active: map[string]bool{}}
	if v, ok := params["vhost"].(string); ok && v != "" {
		w.vhost = v
	}
	if v, ok := params["queues"].([]string); ok {
		w.queues = v
	}
	if v, ok := params["conditions"].([]string); ok && len(v) > 0 {
		w.conditions = v
	}
	if v, ok := params["depth_threshold"].(int64); ok {
		w.threshold = v
	}
	return w
}

// read returns the watched queues' live state. A named queue that does not exist is skipped, since a watch outlives queues that come and go.
func (w *watch) read(ctx context.Context) ([]queueStatus, error) {
	if len(w.queues) == 0 {
		qs, err := w.c.queueStatuses(ctx, w.vhost, w.pageSize)
		if err != nil {
			return nil, fmt.Errorf("listing queues of virtual host %q: %w", w.vhost, err)
		}
		return qs, nil
	}
	var out []queueStatus
	for _, name := range w.queues {
		q, err := w.c.queueStatus(ctx, w.vhost, name)
		if isNotFound(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("reading queue %q in virtual host %q: %w", name, w.vhost, err)
		}
		out = append(out, *q)
	}
	return out, nil
}

// poll reads every watched queue once and emits what newly holds.
func (w *watch) poll(ctx context.Context, now time.Time, emit func(pluginsdk.TriggerEvent) error) error {
	queues, err := w.read(ctx)
	if err != nil {
		return err
	}
	holding := map[string]bool{}
	for _, q := range queues {
		for _, ev := range w.events(q, now) {
			holding[ev.Fingerprint] = true
			if w.active[ev.Fingerprint] {
				continue
			}
			if err := emit(ev); err != nil {
				return fmt.Errorf("emitting an event for queue %q: %w", q.Name, err)
			}
			w.active[ev.Fingerprint] = true
		}
	}
	// A condition that no longer holds clears, so it can fire again when it returns.
	for fp := range w.active {
		if !holding[fp] {
			delete(w.active, fp)
		}
	}
	return nil
}

// events returns the events a queue's current state raises. A stream keeps every message until its retention removes it, so its depth is no sign of trouble and only its consumers are watched.
func (w *watch) events(q queueStatus, now time.Time) []pluginsdk.TriggerEvent {
	var out []pluginsdk.TriggerEvent
	vh := q.VHost
	if vh == "" {
		vh = w.vhost
	}
	base := func(condition string) pluginsdk.TriggerEvent {
		return pluginsdk.TriggerEvent{
			Trigger: triggerQueueUnhealthy,
			Target:  pluginsdk.TriggerTarget{Kind: kindQueue, Namespace: vh, Name: q.Name},
			Facts: map[string]any{
				"condition":       condition,
				"queue_type":      q.Type,
				"messages":        q.Messages,
				"consumers":       q.Consumers,
				"depth_threshold": w.threshold,
			},
			ObservedAt: now,
			// The counts are left out of the fingerprint, so a queue that stays backed up is one event however its depth moves.
			Fingerprint: pluginsdk.TriggerFingerprint(triggerQueueUnhealthy, condition, vh, q.Name),
		}
	}
	if slices.Contains(w.conditions, conditionDepthExceeded) && q.Type != "stream" && q.Messages > w.threshold {
		out = append(out, base(conditionDepthExceeded))
	}
	if slices.Contains(w.conditions, conditionNoConsumers) && q.Consumers == 0 {
		out = append(out, base(conditionNoConsumers))
	}
	return out
}
