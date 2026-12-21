package prefect

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Triggers poll Prefect and report flow runs that fail as typed events. They only ever read. Which triggers run, and their parameters, comes from the runner's own local policy, never from Marmot.

const (
	triggerFlowRunFailed = "flow_run_failed"
	conditionFailed      = "failed"
	conditionCrashed     = "crashed"
	conditionTimedOut    = "timed_out"

	defaultIntervalMinutes = 5
	maxIntervalMinutes     = 60
	// pollSize is how many of the newest failed runs one poll reads.
	pollSize = 100
	// pollOverlap is how far back each poll reaches past the previous one, so a run whose end Prefect records late, or a clock a little behind, is not missed.
	pollOverlap = 10 * time.Minute
	// seenFor is how long a reported run is remembered, well past the overlap, so it is never reported twice.
	seenFor = 24 * time.Hour
	// maxFact bounds a fact read from Prefect, below the SDK's limit.
	maxFact = 200
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{
		{
			Name:        triggerFlowRunFailed,
			Version:     1,
			Title:       "Flow run failed",
			Description: "Polls Prefect and fires once for each flow run of a watched deployment that ends Failed, Crashed or TimedOut. A run that is retried and fails again fires again. Runs that ended before the watch started are not reported. The state message goes in the event's untrusted detail.",
			Targets:     []pluginsdk.TargetKind{kindFlowRun},
			Conditions:  []string{conditionFailed, conditionCrashed, conditionTimedOut},
			Params: []pluginsdk.ToolParam{
				{Name: "deployments", Description: "Deployments to watch, as flow/deployment. Defaults to every deployment the credentials can read", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 250, Pattern: deploymentParam.Pattern},
				{Name: "interval_minutes", Description: "Minutes between polls. Defaults to 5", Type: pluginsdk.ParamInt, Min: 1, Max: maxIntervalMinutes},
			},
		},
	}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch polls Prefect until ctx ends, emitting an event for each flow run that newly fails.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerFlowRunFailed {
		return fmt.Errorf("unknown trigger %q", trigger)
	}
	config, err := parseConfig(rawConfig)
	if err != nil {
		return err
	}
	w := newWatch(clientFor(config), params, time.Now())
	interval := time.Duration(defaultIntervalMinutes) * time.Minute
	if n, ok := params["interval_minutes"].(int64); ok && n > 0 {
		interval = time.Duration(n) * time.Minute
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := w.poll(ctx, time.Now(), emit); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			// A failed poll is retried at the next tick, reaching back to the last good one, so a blip in Prefect's API neither ends the watch nor loses a failure.
			log.Warn().Err(err).Msg("Polling Prefect failed")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

type watch struct {
	c           *Client
	deployments []string
	// since is when the watch started: runs that ended earlier are history, not news.
	since time.Time
	// last is when the last poll that read every watched deployment ran.
	last time.Time
	// seen holds the fingerprints already reported and when, so each failure is reported once.
	seen map[string]time.Time
	// flowNames and deploymentNames cache names by id; neither changes for an id.
	flowNames       map[string]string
	deploymentNames map[string]string
}

func newWatch(c *Client, params map[string]any, now time.Time) *watch {
	w := &watch{c: c, since: now, seen: map[string]time.Time{}, flowNames: map[string]string{}, deploymentNames: map[string]string{}}
	if v, ok := params["deployments"].([]string); ok {
		w.deployments = v
	}
	return w
}

// poll reads the runs that failed since the last good poll, less the overlap, and emits those not yet reported.
func (w *watch) poll(ctx context.Context, now time.Time, emit func(pluginsdk.TriggerEvent) error) error {
	from := w.since
	if !w.last.IsZero() && w.last.Add(-pollOverlap).After(from) {
		from = w.last.Add(-pollOverlap)
	}
	var ids []string
	for _, name := range w.deployments {
		flow, deployment := splitDeployment(name)
		d, err := w.c.getDeploymentByName(ctx, flow, deployment)
		if errors.Is(err, errNotFound) {
			// A watched deployment that does not exist yet has no runs to report.
			log.Warn().Str("deployment", name).Msg("Watched Prefect deployment not found")
			continue
		}
		if err != nil {
			return fmt.Errorf("reading deployment %s: %w", name, err)
		}
		ids = append(ids, d.ID)
		w.deploymentNames[d.ID] = d.Name
	}
	if len(w.deployments) > 0 && len(ids) == 0 {
		w.last = now
		return nil
	}
	runs, err := w.c.listFailedRuns(ctx, failedRunQuery{DeploymentIDs: ids, EndedAfter: from, Limit: pollSize})
	if err != nil {
		return fmt.Errorf("listing failed flow runs: %w", err)
	}
	for i := range runs {
		r := &runs[i]
		if (r.StateType != "FAILED" && r.StateType != "CRASHED") || r.EndTime == nil {
			continue
		}
		ended, err := time.Parse(time.RFC3339Nano, *r.EndTime)
		if err != nil || ended.Before(w.since) {
			continue
		}
		fp := pluginsdk.TriggerFingerprint(triggerFlowRunFailed, r.ID, r.stateID(), *r.EndTime)
		if _, done := w.seen[fp]; done {
			continue
		}
		flow, deployment, err := w.names(ctx, r)
		if err != nil {
			return err
		}
		if err := emit(runEvent(r, flow, deployment, fp, now)); err != nil {
			return fmt.Errorf("emitting an event for flow run %s: %w", r.ID, err)
		}
		w.seen[fp] = now
	}
	w.last = now
	for fp, at := range w.seen {
		if now.Sub(at) > seenFor {
			delete(w.seen, fp)
		}
	}
	return nil
}

// names reads the names of a run's flow and deployment, through the caches.
func (w *watch) names(ctx context.Context, r *flowRunDetail) (string, string, error) {
	flow, ok := w.flowNames[r.FlowID]
	if !ok {
		f, err := w.c.getFlow(ctx, r.FlowID)
		if err != nil {
			return "", "", fmt.Errorf("reading the flow of flow run %s: %w", r.ID, err)
		}
		flow = f.Name
		w.flowNames[r.FlowID] = flow
	}
	id := r.deploymentID()
	deployment, ok := w.deploymentNames[id]
	if !ok && id != "" {
		d, err := w.c.getDeployment(ctx, id)
		if err != nil {
			return "", "", fmt.Errorf("reading the deployment of flow run %s: %w", r.ID, err)
		}
		deployment = d.Name
		w.deploymentNames[id] = deployment
	}
	return flow, deployment, nil
}

// condition names why a run failed. Prefect files a timeout as a Failed state named TimedOut.
func condition(r *flowRunDetail) string {
	switch {
	case r.StateType == "CRASHED":
		return conditionCrashed
	case strings.EqualFold(r.StateName, "TimedOut"):
		return conditionTimedOut
	}
	return conditionFailed
}

// runEvent describes one failed run. The state message, written by the flow, goes only in the untrusted detail.
func runEvent(r *flowRunDetail, flow, deployment, fingerprint string, now time.Time) pluginsdk.TriggerEvent {
	facts := map[string]any{
		"condition":     condition(r),
		"flow_run_id":   r.ID,
		"flow_run_name": factText(r.Name),
		"flow":          factText(flow),
		"state":         r.StateType,
		"state_name":    factText(r.StateName),
		"end_time":      *r.EndTime,
	}
	if deployment != "" {
		facts["deployment"] = factText(flow + "/" + deployment)
	}
	namespace := flow + "/" + deployment
	if deployment == "" || !stampSafe(namespace) {
		namespace = ""
	}
	return pluginsdk.TriggerEvent{
		Trigger:     triggerFlowRunFailed,
		Target:      pluginsdk.TriggerTarget{Kind: kindFlowRun, Namespace: namespace, Name: r.ID},
		Facts:       facts,
		Detail:      clip(r.stateMessage(), pluginsdk.MaxTriggerDetail),
		ObservedAt:  now,
		Fingerprint: fingerprint,
	}
}

// factText makes a name read from Prefect fit a fact: control characters dropped and cut to maxFact bytes on a character boundary.
func factText(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return -1
		}
		return r
	}, s)
	if len(s) <= maxFact {
		return s
	}
	cut := maxFact
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// stampSafe reports whether a value can name an event's target: printable ASCII without spaces, within the SDK's bound.
func stampSafe(s string) bool {
	if s == "" || len(s) > 253 {
		return false
	}
	for _, r := range s {
		if r <= ' ' || r > '~' {
			return false
		}
	}
	return true
}
