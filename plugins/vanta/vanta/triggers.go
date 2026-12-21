package vanta

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Triggers watch Vanta and report tests that start failing as typed events. They only ever read. Which triggers run, and every parameter they take, comes from the runner's own local policy, which passes them to Watch: Marmot never sends a trigger or a parameter to the plugin, it only receives the events.

const (
	triggerTestFailed = "test_failed"

	kindTest pluginsdk.TargetKind = "vanta/test"

	// failingStatus is the status Vanta gives a failing test.
	failingStatus = "NEEDS_ATTENTION"

	defaultPollSeconds = 300
	// maxPollPages bounds the pages one poll reads; a poll with more fails and is tried again at the next.
	maxPollPages = 50
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name:    triggerTestFailed,
		Version: 1,
		Title:   "Vanta test starts failing",
		Description: "Fires when a Vanta test that was not failing at the last poll is failing now. Tests already failing when the watch starts do not fire. " +
			"It polls Vanta's list of tests that need attention. The test's name travels only as untrusted detail; the entities it checks are never read.",
		Targets:    []pluginsdk.TargetKind{kindTest},
		Conditions: []string{"failed"},
		Params: []pluginsdk.ToolParam{
			{Name: "poll_seconds", Description: "How often to ask Vanta. Defaults to 300", Type: pluginsdk.ParamInt, Min: 60, Max: 3600},
		},
	}}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch runs one trigger until ctx ends. Bad credentials fail on the first poll, before any event, so a runner whose policy asks for something Vanta will not allow learns so when it starts rather than by silence.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerTestFailed {
		return status.Errorf(codes.InvalidArgument, "unknown trigger %q", trigger)
	}
	config, err := s.loadConfig(rawConfig)
	if err != nil {
		return err
	}
	w := newFailedWatch(params, emit, s.clock)
	w.c = s.newAPIClient(ctx, config, "marmot-plugin-vanta/triggers")
	return w.run(ctx)
}

// failedWatch polls Vanta's failing tests for one test_failed trigger.
type failedWatch struct {
	c    *client
	emit func(pluginsdk.TriggerEvent) error
	now  func() time.Time
	poll time.Duration
	// failing holds the tests failing at the last complete poll; nil until the first, which only records them.
	failing map[string]bool
}

func newFailedWatch(params map[string]any, emit func(pluginsdk.TriggerEvent) error, now func() time.Time) *failedWatch {
	pollSeconds, ok := pluginsdk.ToolRequest{Params: params}.IntParam("poll_seconds")
	if !ok {
		pollSeconds = defaultPollSeconds
	}
	return &failedWatch{emit: emit, now: now, poll: time.Duration(pollSeconds) * time.Second}
}

func (w *failedWatch) run(ctx context.Context) error {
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
			// Credentials that stop working end the watch; anything else is retried at the next poll.
			if s := statusOf(err); s == http.StatusUnauthorized || s == http.StatusForbidden {
				return status.Error(codes.PermissionDenied, err.Error())
			}
			log.Warn().Err(err).Msg("Vanta poll failed; trying again at the next poll")
		}
	}
}

// pollOnce reads every failing test and reports those that were not failing at the last poll. A poll that fails changes nothing, so the next compares against the same tests.
func (w *failedWatch) pollOnce(ctx context.Context) error {
	observed := w.now().UTC().Truncate(time.Second)
	tests, err := listPages[test](ctx, w.c, "/tests", url.Values{"statusFilter": {failingStatus}}, maxPollPages)
	if err != nil {
		return fmt.Errorf("listing failing Vanta tests: %w", err)
	}
	now := map[string]bool{}
	var fresh []test
	for _, t := range tests {
		if !validID(t.ID) || t.Status != failingStatus || now[t.ID] {
			continue
		}
		now[t.ID] = true
		if w.failing != nil && !w.failing[t.ID] {
			fresh = append(fresh, t)
		}
	}
	w.failing = now
	for _, t := range fresh {
		if err := w.emit(failedEvent(t, observed)); err != nil {
			return err
		}
	}
	return nil
}

func failedEvent(t test, at time.Time) pluginsdk.TriggerEvent {
	flip := oneLine(deref(t.LatestFlipDate))
	facts := map[string]any{
		"condition": "failed",
		"test_id":   capText(t.ID, pluginsdk.MaxTriggerFactLength),
		"status":    failingStatus,
	}
	if c := oneLine(t.Category); c != "" {
		facts["category"] = capText(c, pluginsdk.MaxTriggerFactLength)
	}
	if flip != "" {
		facts["latest_flip_date"] = capText(flip, pluginsdk.MaxTriggerFactLength)
	}
	return pluginsdk.TriggerEvent{
		Trigger:    triggerTestFailed,
		Target:     pluginsdk.TriggerTarget{Kind: kindTest, Name: t.ID},
		Facts:      facts,
		ObservedAt: at,
		Detail:     oneLine(t.Name),
		// The flip date tells one failure of a test from the next, so a host that restarts the watch can drop a repeat.
		Fingerprint: pluginsdk.TriggerFingerprint(triggerTestFailed, "failed", t.ID, flip),
	}
}
