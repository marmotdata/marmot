package datadog

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Triggers watch Datadog and report monitors that start alerting as typed events. They only ever read. Which triggers run, and every parameter they take, comes from the runner's own local policy, which passes them to Watch: Marmot never sends a trigger or a parameter to the plugin, it only receives the events.

const (
	triggerMonitorAlert = "monitor_alert"

	stateAlert = "alert"
	stateWarn  = "warn"

	defaultPollSeconds = 60
)

var monitorStates = []string{stateAlert, stateWarn}

// overallState maps a monitor's overall_state to the trigger's state names.
var overallState = map[string]string{"Alert": stateAlert, "Warn": stateWarn}

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name:    triggerMonitorAlert,
		Version: 1,
		Title:   "Monitor starts alerting",
		Description: "Fires when a monitor tagged with a watched service enters Alert or Warn, once per state change, including monitors already alerting when the watch starts. A monitor that recovers and alerts again fires again. " +
			"The monitor's name travels only as untrusted detail.",
		Targets:    []pluginsdk.TargetKind{kindMonitor},
		Conditions: monitorStates,
		Params: []pluginsdk.ToolParam{
			{Name: "services", Description: "Services to watch, as in their service tag, such as checkout-api", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 100, Pattern: serviceChars},
			{Name: "states", Description: "States to report. Defaults to both", Type: pluginsdk.ParamEnumList, MaxItems: len(monitorStates), Enum: monitorStates},
			{Name: "poll_seconds", Description: "How often to ask Datadog. Defaults to 60", Type: pluginsdk.ParamInt, Min: 30, Max: 600},
		},
	}}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch runs one trigger until ctx ends. Anything wrong with its parameters or access fails on the first poll, before any event, so a runner whose policy asks for something Datadog will not allow learns so when it starts rather than by silence.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerMonitorAlert {
		return status.Errorf(codes.InvalidArgument, "unknown trigger %q", trigger)
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return err
	}
	w, err := newMonitorWatch(s, params, emit)
	if err != nil {
		return err
	}
	if w.c, err = s.newAPIClient(ctx, config, "marmot-plugin-datadog/triggers"); err != nil {
		return err
	}
	return w.run(ctx)
}

// monitorWatch polls Datadog for one monitor_alert trigger.
type monitorWatch struct {
	src      *Source
	c        *client
	emit     func(pluginsdk.TriggerEvent) error
	services []string
	states   []string
	poll     time.Duration
	// last holds each watched monitor's state at the previous poll.
	last map[int64]string
}

func newMonitorWatch(s *Source, params map[string]any, emit func(pluginsdk.TriggerEvent) error) (*monitorWatch, error) {
	services, _ := params["services"].([]string)
	if len(services) == 0 {
		return nil, status.Error(codes.InvalidArgument, "services: name at least one service to watch")
	}
	states, _ := params["states"].([]string)
	if len(states) == 0 {
		states = monitorStates
	}
	pollSeconds, ok := pluginsdk.ToolRequest{Params: params}.IntParam("poll_seconds")
	if !ok {
		pollSeconds = defaultPollSeconds
	}
	return &monitorWatch{
		src:      s,
		emit:     emit,
		services: services,
		states:   states,
		poll:     time.Duration(pollSeconds) * time.Second,
		last:     map[int64]string{},
	}, nil
}

func (w *monitorWatch) run(ctx context.Context) error {
	if err := w.pollOnce(ctx); err != nil {
		return err
	}
	ticker := time.NewTicker(w.poll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		if err := w.pollOnce(ctx); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			// Credentials that stop working end the watch; anything else is retried on the next poll.
			if s := statusOf(err); s == http.StatusUnauthorized || s == http.StatusForbidden {
				return status.Error(codes.PermissionDenied, err.Error())
			}
			log.Warn().Err(err).Msg("Datadog poll failed; trying again at the next poll")
		}
	}
}

// watched is one monitor seen in a poll, with the watched service it was found under.
type watched struct {
	m       monitor
	service string
}

func (w *monitorWatch) pollOnce(ctx context.Context) error {
	var seen []watched
	ids := map[int64]bool{}
	for _, service := range w.services {
		err := w.src.readAll(ctx, w.c, "/api/v1/monitor", url.Values{"monitor_tags": {"service:" + service}}, paging{sizeKey: "page_size", posKey: "page", byPage: true}, func(raw json.RawMessage) (int, error) {
			var page []monitor
			if err := json.Unmarshal(raw, &page); err != nil {
				return 0, fmt.Errorf("decoding monitors: %w", err)
			}
			for _, m := range page {
				if m.ID > 0 && !ids[m.ID] {
					ids[m.ID] = true
					seen = append(seen, watched{m: m, service: service})
				}
			}
			return len(page), nil
		})
		if err != nil {
			return fmt.Errorf("listing the monitors of service %s: %w", service, err)
		}
	}
	slices.SortFunc(seen, func(a, b watched) int { return int(a.m.ID - b.m.ID) })
	now := w.src.clock()
	next := map[int64]string{}
	for _, s := range seen {
		m := s.m
		state := overallState[m.OverallState]
		next[m.ID] = state
		if state == "" || !slices.Contains(w.states, state) || w.last[m.ID] == state {
			continue
		}
		if err := w.emit(monitorEvent(&m, s.service, state, now)); err != nil {
			return err
		}
	}
	w.last = next
	return nil
}

func monitorEvent(m *monitor, service, state string, now time.Time) pluginsdk.TriggerEvent {
	id := strconv.FormatInt(m.ID, 10)
	facts := map[string]any{
		"condition":  state,
		"monitor_id": m.ID,
		"service":    service,
	}
	if m.Type != "" {
		facts["monitor_type"] = capText(m.Type, pluginsdk.MaxTriggerFactLength)
	}
	if m.Priority != nil {
		facts["priority"] = *m.Priority
	}
	observed := now
	if t, err := time.Parse(time.RFC3339, m.OverallStateModified); err == nil {
		observed = t
	}
	return pluginsdk.TriggerEvent{
		Trigger:     triggerMonitorAlert,
		Target:      pluginsdk.TriggerTarget{Kind: kindMonitor, Namespace: service, Name: id},
		Facts:       facts,
		ObservedAt:  observed,
		Fingerprint: pluginsdk.TriggerFingerprint(triggerMonitorAlert, state, id, m.OverallStateModified),
		Detail:      capText(oneLine(strings.TrimSpace(m.Name)), pluginsdk.MaxTriggerDetail),
	}
}
