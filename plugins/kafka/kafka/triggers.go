package kafka

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"github.com/twmb/franz-go/pkg/kadm"
)

// Triggers poll Kafka and report consumer groups falling behind, as typed events. They only ever read. Which triggers run, and their parameters, comes from the runner's own local policy, never from Marmot.

const (
	triggerLag   = "consumer_lag_high"
	conditionLag = "lag_over_threshold"

	defaultIntervalMinutes = 5
	maxIntervalMinutes     = 60
	defaultLagThreshold    = 10000
	maxLagThreshold        = 1 << 50
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{
		{
			Name:        triggerLag,
			Version:     1,
			Title:       "Consumer group lag high",
			Description: "Polls the lag of the watched Kafka consumer groups and fires once when a group's total lag, summed over every partition it has offsets on, rises above the threshold. It clears when the lag falls back to the threshold or below, and can fire again after that.",
			Targets:     []pluginsdk.TargetKind{kindGroup},
			Conditions:  []string{conditionLag},
			Params: []pluginsdk.ToolParam{
				{Name: "groups", Description: "Consumer group IDs to watch, or glob patterns such as billing-*. Defaults to every consumer group in the cluster", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 255},
				{Name: "threshold", Description: "Total lag in messages above which a group fires. Defaults to 10000", Type: pluginsdk.ParamInt, Min: 1, Max: maxLagThreshold},
				{Name: "interval_minutes", Description: "Minutes between polls. Defaults to 5", Type: pluginsdk.ParamInt, Min: 1, Max: maxIntervalMinutes},
			},
		},
	}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch polls Kafka until ctx ends, emitting an event for each new condition.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerLag {
		return fmt.Errorf("unknown trigger %q", trigger)
	}
	sess, err := openSession(ctx, rawConfig, false)
	if err != nil {
		return err
	}
	defer sess.closeClient()
	w := newWatch(sess.admin, params)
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
			// A failed poll is retried at the next tick, so a blip in the cluster does not end the watch.
			log.Warn().Err(err).Msg("Polling Kafka consumer group lag failed")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// lagReader is the part of the admin client a watch uses.
type lagReader interface {
	Lag(ctx context.Context, groups ...string) (kadm.DescribedGroupLags, error)
}

type watch struct {
	admin     lagReader
	groups    []string
	threshold int64
	// active holds the fingerprints already reported that still hold, so each condition is reported once.
	active map[string]bool
}

func newWatch(admin lagReader, params map[string]any) *watch {
	w := &watch{admin: admin, threshold: defaultLagThreshold, active: map[string]bool{}}
	if v, ok := params["groups"].([]string); ok {
		w.groups = v
	}
	if n, ok := params["threshold"].(int64); ok {
		w.threshold = n
	}
	return w
}

// exactGroups returns the groups param when it names groups without patterns, so only those are described.
func (w *watch) exactGroups() ([]string, bool) {
	if len(w.groups) == 0 {
		return nil, false
	}
	for _, g := range w.groups {
		if strings.ContainsAny(g, `*?[\`) {
			return nil, false
		}
	}
	return w.groups, true
}

// poll reads the lag of every watched group once and emits what newly holds.
func (w *watch) poll(ctx context.Context, now time.Time, emit func(pluginsdk.TriggerEvent) error) error {
	exact, isExact := w.exactGroups()
	lags, err := w.admin.Lag(ctx, exact...)
	if err != nil {
		return fmt.Errorf("reading consumer group lag: %w", err)
	}
	var events []pluginsdk.TriggerEvent
	for _, l := range lags.Sorted() {
		if !isExact && len(w.groups) > 0 && !matches(w.groups, l.Group) {
			continue
		}
		if l.State == groupStateDead {
			continue
		}
		if err := l.Error(); err != nil {
			// One group the principal may not describe does not stop the others being watched.
			log.Warn().Err(err).Str("group", l.Group).Msg("Reading the lag of a Kafka consumer group failed")
			continue
		}
		if ev, ok := lagEvent(l, w.threshold, now); ok {
			events = append(events, ev)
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
	// A condition that no longer holds clears, so it can fire again later.
	for fp := range w.active {
		if !holding[fp] {
			delete(w.active, fp)
		}
	}
	return nil
}

// lagEvent returns the event a group's lag raises, if it is above the threshold.
func lagEvent(l kadm.DescribedGroupLag, threshold int64, now time.Time) (pluginsdk.TriggerEvent, bool) {
	byTopic := map[string]int64{}
	var total int64
	for _, ml := range l.Lag.Sorted() {
		if ml.Err != nil || ml.Lag < 0 {
			continue
		}
		byTopic[ml.Topic] += ml.Lag
		total += ml.Lag
	}
	if total <= threshold {
		return pluginsdk.TriggerEvent{}, false
	}
	topics := make([]string, 0, len(byTopic))
	for t := range byTopic {
		topics = append(topics, t)
	}
	sort.Slice(topics, func(i, j int) bool {
		if byTopic[topics[i]] != byTopic[topics[j]] {
			return byTopic[topics[i]] > byTopic[topics[j]]
		}
		return topics[i] < topics[j]
	})
	facts := map[string]any{
		"condition": conditionLag,
		"total_lag": total,
		"threshold": threshold,
		"state":     l.State,
		"members":   int64(len(l.Members)),
		"topics":    int64(len(topics)),
	}
	if len(topics) > 0 {
		facts["most_lagging_topic"] = topics[0]
		facts["most_lagging_topic_lag"] = byTopic[topics[0]]
	}
	return pluginsdk.TriggerEvent{
		Trigger:     triggerLag,
		Target:      pluginsdk.TriggerTarget{Kind: kindGroup, Name: l.Group},
		Facts:       facts,
		ObservedAt:  now,
		Fingerprint: pluginsdk.TriggerFingerprint(triggerLag, l.Group),
	}, true
}
