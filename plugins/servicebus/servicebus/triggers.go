package servicebus

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The one trigger polls the dead-letter counts of the queues and subscriptions the runner's policy names and fires when one rises above the threshold. It only reads. Marmot never sends a trigger or its parameters: they come from the runner's own policy.

const (
	triggerDeadLetters  = "dead_letters_above_threshold"
	conditionAbove      = "dead_letters_above_threshold"
	defaultWatchMinutes = 5
	maxWatchMinutes     = 1440
	maxWatchedEntities  = 64
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name: triggerDeadLetters, Version: 1, Title: "Dead-letter count above threshold",
		Description: "Fires when the dead-letter count of a watched queue or subscription rises above the threshold, once per rise: it fires again only after the count has fallen back to the threshold or below. A count already above the threshold when the watch starts fires at the first poll. Polls every interval_minutes.",
		Targets:     []pluginsdk.TargetKind{kindQueue, kindSubscription},
		Conditions:  []string{conditionAbove},
		Params: []pluginsdk.ToolParam{
			{Name: "entities", Description: "Queues and subscriptions to watch, each as namespace/queue or namespace/topic/Subscriptions/subscription", Type: pluginsdk.ParamStringList, Required: true, MaxItems: maxWatchedEntities, MaxLength: 572, Pattern: namespaceChars + `/` + entityChars},
			{Name: "threshold", Description: "Dead-lettered messages an entity may hold before the trigger fires, from 0", Type: pluginsdk.ParamInt, Required: true, Min: 0, Max: 1 << 40},
			{Name: "interval_minutes", Description: "Minutes between polls, from 1 to 1440. Defaults to 5", Type: pluginsdk.ParamInt, Min: 1, Max: maxWatchMinutes},
		},
	}}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec { return TriggerSpecs() }

type watched struct {
	ns     string
	entity entityRef
}

// Watch runs dead_letters_above_threshold until ctx ends.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerDeadLetters {
		return status.Error(codes.InvalidArgument, "unknown trigger "+trigger)
	}
	config, err := parseConfig(rawConfig)
	if err != nil {
		return err
	}
	entries, _ := params["entities"].([]string)
	if len(entries) == 0 {
		return status.Error(codes.InvalidArgument, triggerDeadLetters+" needs at least one entity")
	}
	var entities []watched
	for _, entry := range entries {
		ns, e, ok := splitEntityRef(entry)
		if !ok {
			return status.Error(codes.InvalidArgument, fmt.Sprintf("%q is not namespace/queue or namespace/topic/Subscriptions/subscription", entry))
		}
		entities = append(entities, watched{ns: ns, entity: e})
	}
	threshold, ok := params["threshold"].(int64)
	if !ok || threshold < 0 {
		return status.Error(codes.InvalidArgument, "threshold must be a whole number from 0")
	}
	every := time.Duration(defaultWatchMinutes) * time.Minute
	if n, ok := params["interval_minutes"].(int64); ok && n > 0 {
		every = time.Duration(n) * time.Minute
	}
	if s.watchInterval > 0 {
		every = s.watchInterval
	}
	be, err := s.backend(ctx, config, "marmot-plugin-servicebus/triggers")
	if err != nil {
		return err
	}
	w := &deadLetterWatch{be: be, entities: entities, threshold: threshold, now: s.clock, above: map[string]bool{}, emit: emit}
	for {
		if err := w.poll(ctx); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		if err := sleepCtx(ctx, every); err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return nil
			}
			return err
		}
	}
}

type deadLetterWatch struct {
	be        backend
	entities  []watched
	threshold int64
	now       func() time.Time
	// namespaces caches the namespaces the backend lists, by lower-case name.
	namespaces map[string]nsInfo
	// above holds, per entity, whether its count was above the threshold at the last poll that read it.
	above map[string]bool
	emit  func(pluginsdk.TriggerEvent) error
}

// poll reads every watched entity once. One that cannot be read is logged and tried again at the next poll, except when Azure refuses the identity, which polling again will not fix.
func (w *deadLetterWatch) poll(ctx context.Context) error {
	if w.namespaces == nil {
		list, err := w.be.namespaces(ctx)
		if err != nil {
			if fatal(err) {
				return err
			}
			log.Warn().Err(err).Msg("Could not list namespaces; trying again at the next poll")
			return ctx.Err()
		}
		w.namespaces = map[string]nsInfo{}
		for _, n := range list {
			w.namespaces[strings.ToLower(n.Name)] = n
		}
	}
	for _, e := range w.entities {
		key := strings.ToLower(e.ns) + "/" + e.entity.path()
		ns, ok := w.namespaces[strings.ToLower(e.ns)]
		if !ok {
			log.Warn().Str("entity", key).Msg("The config does not read this namespace; skipping it")
			continue
		}
		info, err := w.be.runtime(ctx, ns, e.entity)
		if err != nil {
			if fatal(err) {
				return err
			}
			log.Warn().Err(err).Str("entity", key).Msg("Could not read the dead-letter count; trying again at the next poll")
			continue
		}
		if info.DeadLetter == nil {
			log.Warn().Str("entity", key).Msg("Service Bus reported no dead-letter count; trying again at the next poll")
			continue
		}
		count := *info.DeadLetter
		isAbove := count > w.threshold
		wasAbove := w.above[key]
		w.above[key] = isAbove
		if !isAbove || wasAbove {
			continue
		}
		observed := w.now()
		kind := kindQueue
		if e.entity.isSubscription() {
			kind = kindSubscription
		}
		ev := pluginsdk.TriggerEvent{
			Trigger: triggerDeadLetters,
			Target:  pluginsdk.TriggerTarget{Kind: kind, Namespace: ns.Name, Name: capFact(e.entity.path())},
			Facts: map[string]any{
				"condition":         conditionAbove,
				"namespace":         ns.Name,
				"entity":            capFact(e.entity.path()),
				"dead_letter_count": count,
				"threshold":         w.threshold,
			},
			ObservedAt:  observed,
			Fingerprint: pluginsdk.TriggerFingerprint(triggerDeadLetters, key, strconv.FormatInt(observed.UnixNano(), 10)),
			Detail:      fmt.Sprintf("%d dead-lettered messages, above the threshold of %d", count, w.threshold),
		}
		if err := w.emit(ev); err != nil {
			return fmt.Errorf("emitting a %s event: %w", triggerDeadLetters, err)
		}
	}
	return ctx.Err()
}

func fatal(err error) bool {
	s := statusOf(err)
	return s == http.StatusUnauthorized || s == http.StatusForbidden || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// capFact cuts a value to the length a fact may have, on a character boundary, and drops control characters.
func capFact(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
	if len(s) <= pluginsdk.MaxTriggerFactLength {
		return s
	}
	cut := pluginsdk.MaxTriggerFactLength
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return s[:cut]
}
