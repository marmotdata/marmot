package fabric

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The one trigger polls the job instances of the data pipelines, notebooks and Spark job definitions in the workspaces the runner's policy names and reports each one that failed after the watch started. It only reads. Marmot never sends a trigger or its parameters: they come from the runner's own policy.

const (
	triggerJobFailed    = "job_failed"
	conditionFailed     = "job_failed"
	defaultWatchMinutes = 5
	maxWatchMinutes     = 1440
	// watchJobsTop is how many recent job instances of each item one poll looks at.
	watchJobsTop = 20
)

// errorCodePattern is the shape of the error codes Fabric records for a failed job.
var errorCodePattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name: triggerJobFailed, Version: 1, Title: "Job failed",
		Description: "Fires once for each run of a data pipeline, notebook or Spark job definition, scheduled or not, that fails after the watch starts, in the workspaces named. Polls each item's recent job instances every interval_minutes.",
		Targets:     []pluginsdk.TargetKind{kindItem},
		Conditions:  []string{conditionFailed},
		Params: []pluginsdk.ToolParam{
			{Name: "workspaces", Description: "IDs of the workspaces whose items to watch", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 36, Pattern: uuidChars},
			{Name: "items", Description: "IDs of the items to watch. Leave empty to watch every data pipeline, notebook and Spark job definition in the workspaces", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 36, Pattern: uuidChars},
			{Name: "interval_minutes", Description: "Minutes between polls, from 1 to 1440. Defaults to 5", Type: pluginsdk.ParamInt, Min: 1, Max: maxWatchMinutes},
		},
	}}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec { return TriggerSpecs() }

// Watch runs job_failed until ctx ends.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerJobFailed {
		return status.Error(codes.InvalidArgument, "unknown trigger "+trigger)
	}
	config, err := parseConfig(rawConfig)
	if err != nil {
		return err
	}
	c, err := newClient(ctx, config, s, "marmot-plugin-fabric/triggers")
	if err != nil {
		return err
	}
	workspaces, _ := params["workspaces"].([]string)
	if len(workspaces) == 0 {
		return status.Error(codes.InvalidArgument, "job_failed needs at least one workspace")
	}
	only, _ := params["items"].([]string)
	every := time.Duration(defaultWatchMinutes) * time.Minute
	if n, ok := params["interval_minutes"].(int64); ok && n > 0 {
		every = time.Duration(n) * time.Minute
	}
	if s.watchInterval > 0 {
		every = s.watchInterval
	}
	w := &jobWatch{client: c, workspaces: normaliseIDs(workspaces), only: normaliseIDs(only), since: time.Now().UTC(), emitted: map[string]bool{}, emit: emit}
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

type jobWatch struct {
	client     *client
	workspaces []string
	only       []string
	since      time.Time
	emitted    map[string]bool
	emit       func(pluginsdk.TriggerEvent) error
}

// poll reads every watched item's recent job instances once. A workspace or item that cannot be read is logged and tried again at the next poll, except when Fabric refuses the plugin's identity, which polling again will not fix.
func (w *jobWatch) poll(ctx context.Context) error {
	for _, ws := range w.workspaces {
		items, err := listValues[item](ctx, w.client, http.MethodGet, "/workspaces/"+ws+"/items", "value")
		if err != nil {
			if fatal(err) {
				return err
			}
			log.Warn().Err(err).Str("workspace", ws).Msg("Could not list items; trying again at the next poll")
			continue
		}
		for _, it := range sortedByID(items, func(i item) string { return i.ID }) {
			id := lower(it.ID)
			if !slices.Contains(runnableTypes, it.Type) || !uuidPattern.MatchString(id) || (len(w.only) > 0 && !slices.Contains(w.only, id)) {
				continue
			}
			if err := w.item(ctx, ws, id, it); err != nil {
				return err
			}
		}
	}
	return ctx.Err()
}

func fatal(err error) bool {
	return statusOf(err) == http.StatusUnauthorized || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func (w *jobWatch) item(ctx context.Context, ws, id string, it item) error {
	jobs, err := recentJobs(ctx, w.client, "/workspaces/"+ws+"/items/"+id, watchJobsTop)
	if err != nil {
		if fatal(err) {
			return err
		}
		log.Warn().Err(err).Str("item", id).Msg("Could not read job instances; trying again at the next poll")
		return nil
	}
	// Oldest first, so events leave in the order the runs failed.
	slices.Reverse(jobs)
	for _, j := range jobs {
		jid := lower(j.ID)
		if j.Status != jobFailed || !uuidPattern.MatchString(jid) || w.emitted[jid] {
			continue
		}
		ended, ok := parseJobTime(j.EndTimeUtc)
		if !ok || !ended.After(w.since) {
			continue
		}
		facts := map[string]any{
			"condition":       conditionFailed,
			"workspace_id":    ws,
			"item_id":         id,
			"item_type":       it.Type,
			"item_name":       capFact(it.DisplayName),
			"job_instance_id": jid,
		}
		if errorCodePattern.MatchString(j.JobType) {
			facts["job_type"] = j.JobType
		}
		if errorCodePattern.MatchString(j.InvokeType) {
			facts["invoke_type"] = j.InvokeType
		}
		code, detail := failure(j.FailureReason)
		if code != "" {
			facts["error_code"] = code
		}
		ev := pluginsdk.TriggerEvent{
			Trigger:     triggerJobFailed,
			Target:      pluginsdk.TriggerTarget{Kind: kindItem, Namespace: ws, Name: id},
			Facts:       facts,
			ObservedAt:  ended,
			Fingerprint: pluginsdk.TriggerFingerprint(triggerJobFailed, ws, id, jid),
			Detail:      detail,
		}
		if err := w.emit(ev); err != nil {
			return fmt.Errorf("emitting a job_failed event: %w", err)
		}
		w.emitted[jid] = true
	}
	return nil
}

// failure reads a failed job's failureReason: its errorCode, when it has the shape of one, and its message as the event's untrusted detail.
func failure(raw json.RawMessage) (string, string) {
	var e struct {
		ErrorCode string `json:"errorCode"`
		Message   string `json:"message"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &e) != nil {
		return "", ""
	}
	code := ""
	if errorCodePattern.MatchString(e.ErrorCode) {
		code = e.ErrorCode
	}
	return code, e.Message
}

// capFact cuts a name to the length a fact may have, on a character boundary, and drops control characters.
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
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
