package dbtcloud

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Triggers poll dbt Cloud and report failed runs as typed events. They only ever read. Which triggers run, and every parameter they take, comes from the runner's own local policy, which passes them to Watch.

const (
	triggerRunFailed   = "run_failed"
	conditionRunFailed = "run_failed"
	defaultPollSeconds = 60
	// failedRunsPerPoll is how many of the account's newest failed runs one poll reads.
	failedRunsPerPoll = 50
	// maxSeenRuns bounds the failed runs a watch remembers having reported.
	maxSeenRuns = 1000
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name:        triggerRunFailed,
		Version:     1,
		Title:       "Run failed",
		Description: "Fires once for each dbt Cloud run that fails after the watch starts, in the projects and environments the config covers, naming the job it belongs to. It polls the account's newest failed runs every poll_seconds.",
		Targets:     []pluginsdk.TargetKind{kindJob},
		Conditions:  []string{conditionRunFailed},
		Params: []pluginsdk.ToolParam{
			{Name: "job_ids", Description: "Only runs of these jobs, by ID. Defaults to every job in the config's scope", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 18, Pattern: `[0-9]{1,18}`},
			{Name: "poll_seconds", Description: "Seconds between polls, 60 by default", Type: pluginsdk.ParamInt, Min: 30, Max: 3600},
		},
	}}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch polls for failed runs until ctx ends. Runs that failed before the watch started are not reported.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerRunFailed {
		return status.Errorf(codes.InvalidArgument, "%s is not a trigger of this plugin", trigger)
	}
	cfg, err := parseConfig(rawConfig)
	if err != nil {
		return status.Error(codes.InvalidArgument, err.Error())
	}
	if err := pluginsdk.ValidateStruct(cfg); err != nil {
		return status.Error(codes.InvalidArgument, err.Error())
	}
	var jobIDs []int64
	if list, ok := params["job_ids"].([]string); ok {
		if jobIDs, err = parseIDs("job_ids", list); err != nil {
			return status.Error(codes.InvalidArgument, err.Error())
		}
	}
	interval := defaultPollSeconds * time.Second
	if n, ok := params["poll_seconds"].(int64); ok && n > 0 {
		interval = time.Duration(n) * time.Second
	}
	w := &failedRunWatch{cfg: cfg, c: newClient(ctx, cfg), jobIDs: jobIDs, seen: map[int64]bool{}, emit: emit}
	return w.run(ctx, interval)
}

type failedRunWatch struct {
	cfg    *Config
	c      *client
	jobIDs []int64
	seen   map[int64]bool
	order  []int64
	emit   func(pluginsdk.TriggerEvent) error
	// floor is the newest run forgotten from seen, so a forgotten run is never reported twice; nothing at or below it is reported.
	floor int64
}

func (w *failedRunWatch) run(ctx context.Context, interval time.Duration) error {
	runs, err := w.c.recentFailedRuns(ctx, failedRunsPerPoll)
	if err != nil {
		return fmt.Errorf("reading failed runs: %w", err)
	}
	// Runs that had already failed when the watch started are marked seen, so only later failures are reported, including a run started before the watch that fails after it.
	for _, r := range runs {
		w.remember(r.ID)
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		if err := w.poll(ctx); err != nil {
			if s := statusOf(err); s == http.StatusUnauthorized || s == http.StatusForbidden {
				return err
			}
			if ctx.Err() != nil {
				return nil
			}
			log.Warn().Err(err).Msg("polling dbt Cloud for failed runs; trying again at the next poll")
		}
	}
}

// poll reports, oldest first, each failed run in scope that has not been seen.
func (w *failedRunWatch) poll(ctx context.Context) error {
	runs, err := w.c.recentFailedRuns(ctx, failedRunsPerPoll)
	if err != nil {
		return err
	}
	slices.SortFunc(runs, func(a, b run) int { return compareID(a.ID, b.ID) })
	for _, r := range runs {
		if r.ID <= w.floor || w.seen[r.ID] || r.Status != runError || !w.cfg.readable(r.ProjectID, r.EnvironmentID) {
			continue
		}
		if len(w.jobIDs) > 0 && !slices.Contains(w.jobIDs, r.JobDefinitionID) {
			continue
		}
		if err := w.emit(failedRunEvent(r)); err != nil {
			return fmt.Errorf("emitting failed run %d: %w", r.ID, err)
		}
		w.remember(r.ID)
	}
	return nil
}

func (w *failedRunWatch) remember(id int64) {
	w.seen[id] = true
	w.order = append(w.order, id)
	if len(w.order) > maxSeenRuns {
		delete(w.seen, w.order[0])
		w.floor = max(w.floor, w.order[0])
		w.order = w.order[1:]
	}
}

func failedRunEvent(r run) pluginsdk.TriggerEvent {
	observed := time.Now()
	// dbt Cloud writes times both as RFC 3339 and with a space for the T, such as 2026-12-01 10:05:00.123456+00:00.
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05.999999999Z07:00"} {
		if t, err := time.Parse(layout, r.FinishedAt); err == nil {
			observed = t
			break
		}
	}
	return pluginsdk.TriggerEvent{
		Trigger: triggerRunFailed,
		Target:  pluginsdk.TriggerTarget{Kind: kindJob, Namespace: strconv.FormatInt(r.EnvironmentID, 10), Name: strconv.FormatInt(r.JobDefinitionID, 10)},
		Facts: map[string]any{
			"condition":      conditionRunFailed,
			"run_id":         r.ID,
			"job_id":         r.JobDefinitionID,
			"environment_id": r.EnvironmentID,
			"project_id":     r.ProjectID,
		},
		ObservedAt:  observed,
		Fingerprint: pluginsdk.TriggerFingerprint(triggerRunFailed, strconv.FormatInt(r.ID, 10)),
		Detail:      r.StatusMessage,
	}
}
