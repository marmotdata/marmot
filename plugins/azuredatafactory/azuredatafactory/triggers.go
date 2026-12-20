package azuredatafactory

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The one trigger polls the runs of the factories the runner's policy names and reports each pipeline run that failed after the watch started. It only reads. Marmot never sends a trigger or its parameters: they come from the runner's own policy.

const (
	triggerRunFailed    = "pipeline_run_failed"
	conditionFailed     = "pipeline_run_failed"
	defaultWatchMinutes = 5
	maxWatchMinutes     = 1440
	// watchOverlap is how far back each poll looks before the previous one, for runs Data Factory records late.
	watchOverlap = 10 * time.Minute
	// watchRunsPerPoll bounds the failed runs one poll reads from one factory.
	watchRunsPerPoll = 500
)

var factoryEntryPattern = regexp.MustCompile(`^` + resourceGroupChars + `/` + factoryChars + `$`)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name: triggerRunFailed, Version: 1, Title: "Pipeline run failed",
		Description: "Fires once for each pipeline run that fails after the watch starts, in the factories named. Polls each factory's runs every interval_minutes.",
		Targets:     []pluginsdk.TargetKind{kindPipeline},
		Conditions:  []string{conditionFailed},
		Params: []pluginsdk.ToolParam{
			{Name: "factories", Description: "Factories whose pipeline runs to watch, each as resource group/factory", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 154, Pattern: resourceGroupChars + `/` + factoryChars},
			{Name: "interval_minutes", Description: "Minutes between polls, from 1 to 1440. Defaults to 5", Type: pluginsdk.ParamInt, Min: 1, Max: maxWatchMinutes},
		},
	}}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec { return TriggerSpecs() }

// Watch runs pipeline_run_failed until ctx ends.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerRunFailed {
		return status.Error(codes.InvalidArgument, "unknown trigger "+trigger)
	}
	config, err := parseConfig(rawConfig)
	if err != nil {
		return err
	}
	c, err := newClient(ctx, config, s, "marmot-plugin-azuredatafactory/triggers")
	if err != nil {
		return err
	}
	factories, _ := params["factories"].([]string)
	if len(factories) == 0 {
		return status.Error(codes.InvalidArgument, "pipeline_run_failed needs at least one factory")
	}
	for _, f := range factories {
		if !factoryEntryPattern.MatchString(f) {
			return status.Error(codes.InvalidArgument, fmt.Sprintf("%q is not resource group/factory", f))
		}
	}
	every := time.Duration(defaultWatchMinutes) * time.Minute
	if n, ok := params["interval_minutes"].(int64); ok && n > 0 {
		every = time.Duration(n) * time.Minute
	}
	if s.watchInterval > 0 {
		every = s.watchInterval
	}
	start := s.clock()
	w := &runWatch{client: c, factories: factories, since: start, last: start, now: s.clock, emitted: map[string]time.Time{}, emit: emit}
	for {
		if err := w.poll(ctx); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		if err := c.sleep(ctx, every); err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return nil
			}
			return err
		}
	}
}

type runWatch struct {
	client    *client
	factories []string
	// since is when the watch started: runs that ended before it are never reported.
	since time.Time
	// last is when the previous poll started.
	last time.Time
	now  func() time.Time
	// emitted holds the runs already reported, with when they were last updated, so a run seen by two overlapping polls fires once.
	emitted map[string]time.Time
	emit    func(pluginsdk.TriggerEvent) error
}

// poll reads every watched factory's failed runs once. A factory that cannot be read is logged and tried again at the next poll, except when Azure refuses the identity, which polling again will not fix.
func (w *runWatch) poll(ctx context.Context) error {
	now := w.now()
	from := w.last.Add(-watchOverlap)
	if from.Before(w.since) {
		from = w.since
	}
	for _, entry := range w.factories {
		rg, f, _ := strings.Cut(entry, "/")
		filter := runFilter{
			LastUpdatedAfter:  timestamp(from),
			LastUpdatedBefore: timestamp(now.Add(time.Minute)),
			Filters:           []queryFilter{{Operand: "Status", Operator: "Equals", Values: []string{runStatusFailed}}},
			OrderBy:           []queryOrder{{OrderBy: "RunEnd", Order: "ASC"}},
		}
		runs, _, err := w.client.queryRuns(ctx, w.client.factoryPath(rg, f), filter, watchRunsPerPoll)
		if err != nil {
			if fatal(err) {
				return err
			}
			log.Warn().Err(err).Str("factory", entry).Msg("Could not query pipeline runs; trying again at the next poll")
			continue
		}
		for _, r := range runs {
			if err := w.report(rg, f, r); err != nil {
				return err
			}
		}
	}
	w.last = now
	// A later poll asks only for runs updated after this poll's window began, so a run last updated before it cannot be returned again.
	for id, updated := range w.emitted {
		if updated.Before(from) {
			delete(w.emitted, id)
		}
	}
	return ctx.Err()
}

func fatal(err error) bool {
	s := statusOf(err)
	return s == http.StatusUnauthorized || s == http.StatusForbidden || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func (w *runWatch) report(rg, f string, r pipelineRun) error {
	if r.Status != runStatusFailed || !uuidPattern.MatchString(r.RunID) {
		return nil
	}
	id := strings.ToLower(r.RunID)
	if _, done := w.emitted[id]; done {
		return nil
	}
	ended, err := time.Parse(time.RFC3339Nano, r.RunEnd)
	if err != nil || !ended.After(w.since) {
		return nil
	}
	facts := map[string]any{
		"condition":      conditionFailed,
		"resource_group": rg,
		"factory":        f,
		"pipeline":       capFact(r.PipelineName),
		"run_id":         id,
	}
	if r.InvokedBy != nil && r.InvokedBy.InvokedByType != "" {
		facts["invoked_by_type"] = capFact(r.InvokedBy.InvokedByType)
	}
	ev := pluginsdk.TriggerEvent{
		Trigger:     triggerRunFailed,
		Target:      pluginsdk.TriggerTarget{Kind: kindPipeline, Namespace: rg + "/" + f, Name: capFact(r.PipelineName)},
		Facts:       facts,
		ObservedAt:  ended,
		Fingerprint: pluginsdk.TriggerFingerprint(triggerRunFailed, strings.ToLower(rg), strings.ToLower(f), id),
		Detail:      capText(r.Message, pluginsdk.MaxTriggerDetail),
	}
	if err := w.emit(ev); err != nil {
		return fmt.Errorf("emitting a pipeline_run_failed event: %w", err)
	}
	updated := ended
	if t, err := time.Parse(time.RFC3339Nano, r.LastUpdated); err == nil && t.After(updated) {
		updated = t
	}
	w.emitted[id] = updated
	return nil
}

// capFact cuts a value to the length a fact may have, on a character boundary, and drops control characters.
func capFact(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
	return capText(s, pluginsdk.MaxTriggerFactLength)
}
