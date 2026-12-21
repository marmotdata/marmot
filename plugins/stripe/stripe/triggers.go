package stripe

import (
	"context"
	"fmt"
	"slices"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	stripego "github.com/stripe/stripe-go/v87"
)

// Triggers poll Stripe and report webhook endpoints Stripe has disabled as typed events. They only ever read. Which triggers run, and their parameters, comes from the runner's own local policy, never from Marmot.

const (
	triggerWebhookDisabled = "webhook_endpoint_disabled"
	kindWebhook            = pluginsdk.TargetKind("stripe/webhook")

	defaultIntervalMinutes = 5
	maxIntervalMinutes     = 60
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{
		{
			Name:        triggerWebhookDisabled,
			Version:     1,
			Title:       "Webhook endpoint disabled",
			Description: "Polls Stripe's webhook endpoints and fires once when one is disabled, by someone or by Stripe after deliveries kept failing, so the system behind it stops receiving events. Enabling the endpoint again clears it.",
			Targets:     []pluginsdk.TargetKind{kindWebhook},
			Params: []pluginsdk.ToolParam{
				{Name: "endpoints", Description: "IDs of the webhook endpoints to watch. Defaults to every endpoint the key can see", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 255},
				{Name: "interval_minutes", Description: "Minutes between polls. Defaults to 5", Type: pluginsdk.ParamInt, Min: 1, Max: maxIntervalMinutes},
			},
		},
	}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch polls Stripe until ctx ends, emitting an event for each newly disabled endpoint.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerWebhookDisabled {
		return fmt.Errorf("unknown trigger %q", trigger)
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return err
	}
	w := newWatch(s.client(ctx, config).webhookEndpoints, params)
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
			// A failed poll is retried at the next tick, so a blip in Stripe's API does not end the watch.
			log.Warn().Err(err).Msg("Polling Stripe failed")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

type watch struct {
	list      func(context.Context) ([]*stripego.WebhookEndpoint, error)
	endpoints []string
	// active holds the endpoints already reported that are still disabled, so each is reported once.
	active map[string]bool
}

func newWatch(list func(context.Context) ([]*stripego.WebhookEndpoint, error), params map[string]any) *watch {
	w := &watch{list: list, active: map[string]bool{}}
	if v, ok := params["endpoints"].([]string); ok {
		w.endpoints = v
	}
	return w
}

// poll reads the webhook endpoints once and emits each newly disabled one.
func (w *watch) poll(ctx context.Context, now time.Time, emit func(pluginsdk.TriggerEvent) error) error {
	endpoints, err := w.list(ctx)
	if err != nil {
		return fmt.Errorf("listing Stripe webhook endpoints: %w", describe(err))
	}
	disabled := map[string]bool{}
	for _, e := range endpoints {
		if len(w.endpoints) > 0 && !slices.Contains(w.endpoints, e.ID) {
			continue
		}
		if e.Status != "disabled" {
			continue
		}
		disabled[e.ID] = true
		if w.active[e.ID] {
			continue
		}
		facts := map[string]any{"status": e.Status, "livemode": e.Livemode, "enabled_event_count": int64(len(e.EnabledEvents))}
		if host := urlHost(e.URL); host != "" {
			facts["url_host"] = host
		}
		ev := pluginsdk.TriggerEvent{
			Target:      pluginsdk.TriggerTarget{Kind: kindWebhook, Name: e.ID},
			Facts:       facts,
			ObservedAt:  now,
			Fingerprint: pluginsdk.TriggerFingerprint(triggerWebhookDisabled, e.ID),
			// The description is text people wrote in Stripe.
			Detail: e.Description,
		}
		if err := emit(ev); err != nil {
			return fmt.Errorf("emitting an event for webhook endpoint %s: %w", e.ID, err)
		}
		w.active[e.ID] = true
	}
	// An endpoint enabled again clears, so a later disable fires again.
	for id := range w.active {
		if !disabled[id] {
			delete(w.active, id)
		}
	}
	return nil
}
