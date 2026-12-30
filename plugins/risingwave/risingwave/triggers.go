package risingwave

import (
	"context"
	"fmt"
	"strconv"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Triggers poll RisingWave's event log and report sinks that start failing. They only ever read. RisingWave logs a SINK_FAIL event each time a sink fails to write and retries, but records no event for a failing source, so sources are not watched.

const (
	triggerSinkFailing = "sink_failing"
	conditionSinkFail  = "sink_failed"

	defaultPollMinutes  = 1
	maxPollMinutes      = 60
	defaultClearMinutes = 10
	maxClearMinutes     = 1440
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name:        triggerSinkFailing,
		Version:     1,
		Title:       "Sink failing",
		Description: "Polls RisingWave's event log and fires once when a sink starts failing to write. The sink clears once it has gone clear_after_minutes without a failure, and a later failure fires again.",
		Targets:     []pluginsdk.TargetKind{kindSink},
		Conditions:  []string{conditionSinkFail},
		Params: []pluginsdk.ToolParam{
			{Name: "interval_minutes", Description: "Minutes between polls. Defaults to 1", Type: pluginsdk.ParamInt, Min: 1, Max: maxPollMinutes},
			{Name: "clear_after_minutes", Description: "Minutes without a failure after which a sink counts as recovered. Defaults to 10", Type: pluginsdk.ParamInt, Min: 1, Max: maxClearMinutes},
		},
	}}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// failureReader reads SINK_FAIL events after a time, and the server's clock, so a fake can stand in for RisingWave in tests.
type failureReader interface {
	now(ctx context.Context) (time.Time, error)
	failuresSince(ctx context.Context, since time.Time) ([]sinkFailureEvent, error)
}

type connReader struct{ cfg *Config }

func (r connReader) now(ctx context.Context) (time.Time, error) {
	conn, err := connect(ctx, r.cfg, r.cfg.Database)
	if err != nil {
		return time.Time{}, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	var t time.Time
	if err := conn.QueryRow(ctx, "SELECT pg_catalog.now()").Scan(&t); err != nil {
		return time.Time{}, fmt.Errorf("reading the server clock: %w", err)
	}
	return t, nil
}

func (r connReader) failuresSince(ctx context.Context, since time.Time) ([]sinkFailureEvent, error) {
	conn, err := connect(ctx, r.cfg, r.cfg.Database)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	return readSinkFailures(ctx, conn, nil, since, 0)
}

// Watch polls RisingWave until ctx ends, emitting an event when a sink starts failing.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerSinkFailing {
		return fmt.Errorf("unknown trigger %q", trigger)
	}
	config, err := parseConfig(rawConfig)
	if err != nil {
		return err
	}
	w := newSinkWatch(connReader{cfg: config}, params)
	interval := time.Duration(defaultPollMinutes) * time.Minute
	if n, ok := params["interval_minutes"].(int64); ok {
		interval = time.Duration(n) * time.Minute
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := w.poll(ctx, emit); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			// A failed poll is retried at the next tick, so a blip does not end the watch.
			log.Warn().Err(err).Msg("Polling RisingWave failed")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

type sinkWatch struct {
	r          failureReader
	clearAfter time.Duration
	// failing holds, per sink id, the time of the failure that started its current episode.
	failing map[int32]time.Time
}

func newSinkWatch(r failureReader, params map[string]any) *sinkWatch {
	w := &sinkWatch{r: r, clearAfter: time.Duration(defaultClearMinutes) * time.Minute, failing: map[int32]time.Time{}}
	if n, ok := params["clear_after_minutes"].(int64); ok {
		w.clearAfter = time.Duration(n) * time.Minute
	}
	return w
}

// poll reads the failures within the clear window and emits one event per sink that was not already failing.
func (w *sinkWatch) poll(ctx context.Context, emit func(pluginsdk.TriggerEvent) error) error {
	now, err := w.r.now(ctx)
	if err != nil {
		return err
	}
	events, err := w.r.failuresSince(ctx, now.Add(-w.clearAfter))
	if err != nil {
		return err
	}
	// Events come newest first, so the last one seen per sink is its oldest in the window and the first its newest.
	newest := map[int32]sinkFailureEvent{}
	oldest := map[int32]time.Time{}
	for _, e := range events {
		if _, ok := newest[e.SinkID]; !ok {
			newest[e.SinkID] = e
		}
		oldest[e.SinkID] = e.At
	}
	for id := range w.failing {
		if _, ok := newest[id]; !ok {
			delete(w.failing, id)
		}
	}
	for id, e := range newest {
		if _, ok := w.failing[id]; ok {
			continue
		}
		start := oldest[id]
		ev := pluginsdk.TriggerEvent{
			Target: pluginsdk.TriggerTarget{Kind: kindSink, Name: e.SinkName},
			Facts: map[string]any{
				"condition": conditionSinkFail,
				"sink_id":   int64(id),
				"sink_name": e.SinkName,
				"connector": e.Connector,
				"failed_at": e.At.UTC().Format(time.RFC3339),
			},
			ObservedAt: now,
			// The episode's first failure is part of the fingerprint, so a sink that recovers and fails again is a new event.
			Fingerprint: pluginsdk.TriggerFingerprint(triggerSinkFailing, conditionSinkFail, strconv.Itoa(int(id)), start.UTC().Format(time.RFC3339Nano)),
			Detail:      e.Error,
		}
		if err := emit(ev); err != nil {
			return fmt.Errorf("emitting an event for sink %s: %w", e.SinkName, err)
		}
		w.failing[id] = start
	}
	return nil
}
