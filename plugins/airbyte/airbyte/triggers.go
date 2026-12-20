package airbyte

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Triggers poll Airbyte for jobs that went wrong and report them as typed events. They only read. Which triggers run, and every parameter they take, comes from the runner's own local policy, which passes them to Watch: Marmot never sends a trigger or its parameters to the plugin, it only receives the events.

const triggerSyncFailed = "sync_failed"

const (
	defaultIntervalSeconds = 60
	minIntervalSeconds     = 30
	maxIntervalSeconds     = 3600
	defaultLookbackMinutes = 60
	maxLookbackMinutes     = 1440
	// maxPollPages bounds the pages of jobs one poll reads for one status.
	maxPollPages = 10
	// pollOverlap re-reads a little of the previous window each poll, so a job updated as a poll ran is not missed.
	pollOverlap = time.Minute
)

// failedConditions are the job statuses sync_failed reports, each its own condition.
var failedConditions = []string{"failed", "incomplete"}

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name:        triggerSyncFailed,
		Version:     1,
		Title:       "Sync failed",
		Description: "Fires once per job when a sync job of a connection in the configured workspaces fails, or is left incomplete with attempts that failed. It polls the job list every interval_seconds.",
		Targets:     []pluginsdk.TargetKind{kindConnection},
		Conditions:  failedConditions,
		Params: []pluginsdk.ToolParam{
			{Name: "connections", Description: "IDs of the connections to watch. Empty watches every connection in the configured workspaces", Type: pluginsdk.ParamStringList, MaxItems: pluginsdk.MaxListParamItems, MaxLength: 36, Pattern: connectionParam.Pattern},
			{Name: "conditions", Description: "Job statuses to report. Defaults to both", Type: pluginsdk.ParamEnumList, MaxItems: len(failedConditions), Enum: failedConditions},
			{Name: "interval_seconds", Description: "How often to poll, in seconds. Defaults to 60", Type: pluginsdk.ParamInt, Min: minIntervalSeconds, Max: maxIntervalSeconds},
			{Name: "lookback_minutes", Description: "How far before the watch starts to look for failed jobs, in minutes. Defaults to 60", Type: pluginsdk.ParamInt, Min: 0, Max: maxLookbackMinutes},
		},
	}}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch polls for failed sync jobs until ctx ends.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerSyncFailed {
		return fmt.Errorf("unknown trigger %q", trigger)
	}
	config, err := parseConfig(rawConfig)
	if err != nil {
		return err
	}
	w := newFailedJobWatch(newClient(ctx, config, "marmot-plugin-airbyte/triggers"), config, params, time.Now())
	interval := time.Duration(intParam(params, "interval_seconds", defaultIntervalSeconds)) * time.Second
	for {
		if err := w.poll(ctx, time.Now(), emit); err != nil {
			// Credentials that stop working end the watch, so the runner reports it; anything else is retried at the next poll.
			if code := statusOf(err); code == 401 || code == 403 {
				return err
			}
			if ctx.Err() != nil {
				return nil
			}
			log.Warn().Err(err).Msg("Polling Airbyte jobs failed; trying again at the next interval")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(interval):
		}
	}
}

func intParam(params map[string]any, name string, fallback int64) int64 {
	switch v := params[name].(type) {
	case int64:
		return v
	case int:
		return int64(v)
	case float64:
		return int64(v)
	}
	return fallback
}

func listParam(params map[string]any, name string) []string {
	switch v := params[name].(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// failedJobWatch remembers which jobs it has reported, so each failure fires once.
type failedJobWatch struct {
	client      *client
	workspaces  []string
	connections []string
	conditions  []string
	since       time.Time
	seen        map[string]time.Time
}

func newFailedJobWatch(c *client, config *Config, params map[string]any, start time.Time) *failedJobWatch {
	conditions := listParam(params, "conditions")
	if len(conditions) == 0 {
		conditions = failedConditions
	}
	lookback := time.Duration(intParam(params, "lookback_minutes", defaultLookbackMinutes)) * time.Minute
	return &failedJobWatch{
		client:      c,
		workspaces:  config.Workspaces,
		connections: listParam(params, "connections"),
		conditions:  conditions,
		since:       start.Add(-lookback),
		seen:        map[string]time.Time{},
	}
}

// poll reads the jobs updated since the last poll with each watched status and emits one event per job not reported before.
func (w *failedJobWatch) poll(ctx context.Context, now time.Time, emit func(pluginsdk.TriggerEvent) error) error {
	for _, status := range w.conditions {
		for pageNo := 0; pageNo < maxPollPages; pageNo++ {
			jobs, err := w.client.listJobs(ctx, jobFilter{
				WorkspaceIDs:   w.workspaces,
				Status:         status,
				JobType:        "sync",
				UpdatedAtStart: w.since,
				OrderBy:        "updatedAt|DESC",
				Limit:          maxListJobs,
				Offset:         pageNo * maxListJobs,
			})
			if err != nil {
				return err
			}
			for _, j := range jobs {
				if err := w.report(j, status, now, emit); err != nil {
					return err
				}
			}
			if len(jobs) < maxListJobs {
				break
			}
		}
	}
	w.since = now.Add(-pollOverlap)
	// A job is reported once; forget it once it can no longer come back in a window.
	for key, at := range w.seen {
		if at.Before(w.since.Add(-24 * time.Hour)) {
			delete(w.seen, key)
		}
	}
	return nil
}

func (w *failedJobWatch) report(j job, status string, now time.Time, emit func(pluginsdk.TriggerEvent) error) error {
	if j.Status != status || j.ConnectionID == "" {
		return nil
	}
	if len(w.connections) > 0 && !slices.ContainsFunc(w.connections, func(id string) bool { return strings.EqualFold(id, j.ConnectionID) }) {
		return nil
	}
	key := strconv.FormatInt(j.JobID, 10) + "/" + status
	if _, done := w.seen[key]; done {
		return nil
	}
	connectionID := strings.ToLower(j.ConnectionID)
	facts := map[string]any{
		"condition":     status,
		"job_id":        j.JobID,
		"job_type":      j.JobType,
		"connection_id": connectionID,
	}
	if j.RowsSynced > 0 {
		facts["rows_synced"] = j.RowsSynced
	}
	ev := pluginsdk.TriggerEvent{
		Trigger:     triggerSyncFailed,
		Target:      pluginsdk.TriggerTarget{Kind: kindConnection, Name: connectionID},
		Facts:       facts,
		ObservedAt:  now,
		Fingerprint: pluginsdk.TriggerFingerprint(triggerSyncFailed, status, connectionID, strconv.FormatInt(j.JobID, 10)),
	}
	if err := emit(ev); err != nil {
		return err
	}
	w.seen[key] = now
	return nil
}
